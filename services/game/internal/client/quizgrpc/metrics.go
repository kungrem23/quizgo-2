package quizgrpc

import (
	"context"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

// ClientMetrics measures completed calls to the quiz service, including readiness probes.
func ClientMetrics(reg prometheus.Registerer) grpc.UnaryClientInterceptor {
	duration := promauto.With(reg).NewHistogramVec(prometheus.HistogramOpts{
		Name: "quizgo_game_grpc_client_duration_seconds", Help: "End-to-end duration of quiz RPCs by full method and final status.",
	}, []string{"method", "code"})
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		start := time.Now()
		err := invoke(ctx, method, req, reply, cc, opts...)
		duration.WithLabelValues(method, status.Code(err).String()).Observe(time.Since(start).Seconds())
		return err
	}
}
