package redis_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/kungrem23/quizgo/services/game/internal/application"
	game "github.com/kungrem23/quizgo/services/game/internal/domain"
	redisstore "github.com/kungrem23/quizgo/services/game/internal/store/redis"
	"github.com/redis/go-redis/v9"
)

func TestRoomSnapshotStorage(t *testing.T) {
	address := os.Getenv("GAME_TEST_REDIS_ADDRESS")
	if address == "" {
		t.Skip("GAME_TEST_REDIS_ADDRESS is not set")
	}
	store := redisstore.New(redisstore.Config{Address: address})
	defer store.Close()
	client := redis.NewClient(&redis.Options{Addr: address})
	defer client.Close()
	ctx := context.Background()
	for _, format := range []string{"new", "legacy"} {
		t.Run(format, func(t *testing.T) {
			id := uuid.NewString()
			value := game.Game{ID: id, Code: "T" + id[:5], Phase: game.PhaseLobby, Quiz: game.QuizSnapshot{ID: 1<<53 + 1, Title: "Quiz", Questions: []game.Question{{ID: 1, Text: "Question"}}}}
			key := "game:session:" + id
			index := "game:code:" + value.Code
			t.Cleanup(func() { client.Del(ctx, key, index, "game:room-owner:"+id, "game:room-fence:"+id) })
			if format == "legacy" {
				payload, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				if err = client.Set(ctx, key, payload, time.Minute).Err(); err != nil {
					t.Fatal(err)
				}
				if err = client.Set(ctx, index, id, time.Minute).Err(); err != nil {
					t.Fatal(err)
				}
			} else if err := store.Save(ctx, value, time.Minute); err != nil {
				t.Fatal(err)
			}
			verify := func() {
				t.Helper()
				actual, err := store.GetByID(ctx, id)
				if err != nil || !reflect.DeepEqual(actual, value) {
					t.Fatalf("restored game = %#v, err = %v", actual, err)
				}
			}
			verify()
			if found, err := store.GameIDByCode(ctx, value.Code); err != nil || found != id {
				t.Fatalf("resolve code = %q, %v", found, err)
			}
			lease, ok, err := store.AcquireRoom(ctx, id, application.RoomOwner{InstanceID: "a", InternalURL: "http://a", LeaseID: uuid.NewString()}, time.Minute, time.Minute)
			if err != nil || !ok {
				t.Fatalf("acquire = %t, %v", ok, err)
			}
			stale := lease
			stale.Owner.Fence++
			if err := store.UpdateOwned(ctx, value, time.Hour, stale); !errors.Is(err, application.ErrLeaseLost) {
				t.Fatalf("stale write = %v", err)
			}
			value.Sequence++
			value.CommandReceipts = []game.CommandReceipt{{ParticipantID: "p", Command: "answer", RequestID: "r"}}
			if err := store.UpdateOwned(ctx, value, time.Hour, lease); err != nil {
				t.Fatal(err)
			}
			verify()
			state, err := client.HGet(ctx, key, "state").Bytes()
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err = json.Unmarshal(state, &fields); err != nil {
				t.Fatal(err)
			}
			if _, ok := fields["quiz"]; ok {
				t.Fatal("mutable state includes quiz")
			}
			// Even if passed a different quiz, subsequent state writes preserve the original.
			changed := value
			changed.Quiz = game.QuizSnapshot{}
			if err := store.Update(ctx, changed, time.Hour); err != nil {
				t.Fatal(err)
			}
			verify()
			ttl, err := client.PTTL(ctx, key).Result()
			if err != nil || ttl < 59*time.Minute {
				t.Fatalf("snapshot TTL = %s, %v", ttl, err)
			}
			if err := client.Del(ctx, key).Err(); err != nil {
				t.Fatal(err)
			}
			if err := store.UpdateOwned(ctx, value, time.Hour, lease); !errors.Is(err, game.ErrGameNotFound) {
				t.Fatalf("write after expiry = %v", err)
			}
			if _, err := store.GetByID(ctx, id); !errors.Is(err, game.ErrGameNotFound) {
				t.Fatalf("read after expiry = %v", err)
			}
		})
	}
}
