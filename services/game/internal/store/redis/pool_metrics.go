package redisstore

import (
	"context"
	"net"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/redis/go-redis/v9"
)

func (s *Store) RegisterPoolMetrics(reg prometheus.Registerer) {
	factory := promauto.With(prometheus.WrapRegistererWithPrefix("quizgo_game_redis_pool_", reg))
	factory.NewGaugeFunc(prometheus.GaugeOpts{Name: "connections_in_use", Help: "Open Redis connections outside the idle pool."}, func() float64 {
		stats := s.client.PoolStats()
		return max(0, float64(stats.TotalConns)-float64(stats.IdleConns))
	})
	factory.NewGaugeFunc(prometheus.GaugeOpts{Name: "size", Help: "Configured Redis connection pool size."}, func() float64 { return float64(s.client.Options().PoolSize) })
	factory.NewCounterFunc(prometheus.CounterOpts{Name: "waits_total", Help: "Redis pool waits."}, func() float64 { return float64(s.client.PoolStats().WaitCount) })
	factory.NewCounterFunc(prometheus.CounterOpts{Name: "wait_seconds_total", Help: "Cumulative Redis pool wait time."}, func() float64 { return time.Duration(s.client.PoolStats().WaitDurationNs).Seconds() })
	factory.NewCounterFunc(prometheus.CounterOpts{Name: "timeouts_total", Help: "Timed out waits for Redis connections."}, func() float64 { return float64(s.client.PoolStats().Timeouts) })
	s.client.AddHook(dialMetrics{factory.NewCounter(prometheus.CounterOpts{Name: "dial_errors_total", Help: "Failed Redis connection attempts."})})
}

type dialMetrics struct{ errors prometheus.Counter }

func (h dialMetrics) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := next(ctx, network, addr)
		if err != nil {
			h.errors.Inc()
		}
		return conn, err
	}
}

func (dialMetrics) ProcessHook(next redis.ProcessHook) redis.ProcessHook { return next }
func (dialMetrics) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
