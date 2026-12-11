package redisstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/kungrem23/quizgo/services/game/internal/application"
	game "github.com/kungrem23/quizgo/services/game/internal/domain"
	"github.com/kungrem23/quizgo/services/game/internal/observability"
	"github.com/redis/go-redis/v9"
)

type Config struct {
	Address  string
	Password string
	DB       int
	Logger   *slog.Logger
	Metrics  *observability.Metrics
}

type Store struct {
	client  *redis.Client
	logger  *slog.Logger
	metrics *observability.Metrics
}

var saveGame = redis.NewScript(`
if redis.call('EXISTS', KEYS[2]) == 1 then
  return 0
end
redis.call('HSET', KEYS[1], 'state', ARGV[1], 'quiz', ARGV[4])
redis.call('PEXPIRE', KEYS[1], ARGV[2])
redis.call('SET', KEYS[2], ARGV[3], 'PX', ARGV[2])
return 1
`)

var readGame = redis.NewScript(`
local kind = redis.call('TYPE', KEYS[1]).ok
if kind == 'none' then return nil end
if kind == 'string' then return {redis.call('GET', KEYS[1])} end
return redis.call('HMGET', KEYS[1], 'state', 'quiz')
`)

var updateGame = redis.NewScript(`
if KEYS[3] and (redis.call('HGET', KEYS[3], 'lease_id') ~= ARGV[4] or redis.call('HGET', KEYS[3], 'fence') ~= ARGV[5]) then
  return -1
end
local kind = redis.call('TYPE', KEYS[1]).ok
if kind == 'none' then return 0 end
if kind == 'string' then
  -- Only legacy rooms need the immutable quiz sent again. On retry we
  -- recheck the lease and replace the old JSON atomically.
  if not ARGV[6] then return -2 end
  redis.call('DEL', KEYS[1])
  redis.call('HSET', KEYS[1], 'quiz', ARGV[6])
end
redis.call('HSET', KEYS[1], 'state', ARGV[1])
redis.call('PEXPIRE', KEYS[1], ARGV[2])
redis.call('SET', KEYS[2], ARGV[3], 'PX', ARGV[2])
if KEYS[4] then redis.call('PEXPIRE', KEYS[4], ARGV[2]) end
return 1
`)

// Shadow the domain object's quiz field to encode only the mutable state.
func marshalState(value game.Game) ([]byte, error) {
	return json.Marshal(struct {
		*game.Game
		Quiz json.RawMessage `json:"quiz,omitempty"`
	}{Game: &value})
}

func New(config Config) *Store {
	return &Store{
		client: redis.NewClient(&redis.Options{
			Addr: config.Address, Password: config.Password, DB: config.DB, Protocol: 2,
		}),
		logger: config.Logger, metrics: config.Metrics,
	}
}

func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.client == nil {
		return errors.New("redis store is not configured")
	}
	defer s.metrics.ObserveRedisOperation("ping", time.Now())
	err := s.client.Ping(ctx).Err()
	s.observeRedisError(ctx, "ping", err)
	return err
}

func (s *Store) Close() error {
	if s == nil || s.client == nil {
		return nil
	}
	return s.client.Close()
}

func (s *Store) Save(ctx context.Context, value game.Game, ttl time.Duration) error {
	if ttl.Milliseconds() <= 0 {
		return errors.New("game TTL must be at least one millisecond")
	}
	payload, err := marshalState(value)
	if err != nil {
		return fmt.Errorf("marshal game: %w", err)
	}
	quiz, err := json.Marshal(value.Quiz)
	if err != nil {
		return fmt.Errorf("marshal quiz: %w", err)
	}
	defer s.metrics.ObserveRedisOperation("save", time.Now())
	result, err := saveGame.Run(ctx, s.client,
		[]string{gameKey(value.ID), codeKey(value.Code)}, payload, strconv.FormatInt(ttl.Milliseconds(), 10), value.ID, quiz,
	).Int()
	if err != nil {
		s.observeRedisError(ctx, "save", err, "game_id", value.ID)
		return err
	}
	if result == 0 {
		return game.ErrJoinCodeTaken
	}
	return nil
}

func (s *Store) Update(ctx context.Context, value game.Game, ttl time.Duration) error {
	return s.update(ctx, value, ttl, nil)
}

func (s *Store) update(ctx context.Context, value game.Game, ttl time.Duration, lease *application.RoomLease) error {
	if ttl.Milliseconds() <= 0 {
		return errors.New("game TTL must be at least one millisecond")
	}
	state, err := marshalState(value)
	if err != nil {
		return fmt.Errorf("marshal game: %w", err)
	}
	keys := []string{gameKey(value.ID), codeKey(value.Code)}
	args := []any{state, ttl.Milliseconds(), value.ID, "", ""}
	operation := "update"
	if lease != nil {
		keys = append(keys, ownerKey(value.ID), fenceKey(value.ID))
		args[3], args[4] = lease.Owner.LeaseID, strconv.FormatUint(lease.Owner.Fence, 10)
		operation = "update_owned"
	}
	defer s.metrics.ObserveRedisOperation(operation, time.Now())
	result, err := updateGame.Run(ctx, s.client, keys, args...).Int()
	if err == nil && result == -2 {
		quiz, marshalErr := json.Marshal(value.Quiz)
		if marshalErr != nil {
			return fmt.Errorf("marshal quiz: %w", marshalErr)
		}
		result, err = updateGame.Run(ctx, s.client, keys, append(args, quiz)...).Int()
	}
	if err != nil {
		s.observeRedisError(ctx, operation, err, "game_id", value.ID)
		return err
	}
	switch result {
	case -1:
		return application.ErrLeaseLost
	case 0:
		return game.ErrGameNotFound
	default:
		return nil
	}
}

func (s *Store) GetByID(ctx context.Context, id string) (game.Game, error) {
	defer s.metrics.ObserveRedisOperation("get_by_id", time.Now())
	parts, err := readGame.Run(ctx, s.client, []string{gameKey(id)}).StringSlice()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return game.Game{}, game.ErrGameNotFound
		}
		s.observeRedisError(ctx, "get_by_id", err, "game_id", id)
		return game.Game{}, err
	}
	var result game.Game
	if err = json.Unmarshal([]byte(parts[0]), &result); err == nil && len(parts) == 2 {
		err = json.Unmarshal([]byte(parts[1]), &result.Quiz)
	}
	if err != nil {
		s.observeRedisResultError(ctx, "get_by_id", err, "game_id", id)
		return game.Game{}, fmt.Errorf("decode game: %w", err)
	}
	return result, nil
}

func (s *Store) GameIDByCode(ctx context.Context, code string) (string, error) {
	defer s.metrics.ObserveRedisOperation("get_by_code", time.Now())
	id, err := s.client.Get(ctx, codeKey(code)).Result()
	if errors.Is(err, redis.Nil) {
		return "", game.ErrGameNotFound
	}
	s.observeRedisError(ctx, "get_by_code", err)
	return id, err
}

func (s *Store) observeRedisError(ctx context.Context, operation string, err error, attributes ...any) {
	if err == nil || errors.Is(err, redis.Nil) {
		return
	}
	if s.metrics != nil {
		s.metrics.RedisError(operation)
	}
	if s.logger != nil {
		fields := []any{"component", "redis", "operation", operation, "error", err}
		fields = append(fields, attributes...)
		s.logger.ErrorContext(ctx, "redis_operation_failed", fields...)
	}
}

func (s *Store) observeRedisResultError(ctx context.Context, operation string, err error, attributes ...any) {
	if err == nil {
		return
	}
	if s.metrics != nil {
		s.metrics.RedisError(operation)
	}
	if s.logger != nil {
		fields := []any{"component", "redis", "operation", operation, "error", err}
		fields = append(fields, attributes...)
		s.logger.ErrorContext(ctx, "redis_result_invalid", fields...)
	}
}

func gameKey(id string) string   { return "game:session:" + id }
func codeKey(code string) string { return "game:code:" + code }
