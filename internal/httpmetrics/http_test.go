package httpmetrics_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kungrem23/quizgo/internal/httpmetrics"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func TestRequestsUseRouteTemplateAndActualStatus(t *testing.T) {
	reg := prometheus.NewRegistry()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /quizzes/{id}", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	})
	handler := httpmetrics.Wrap(reg, "test", mux)
	for _, id := range []string{"private-id-one", "private-id-two"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/quizzes/"+id, nil))
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("CUSTOM", "/private-unknown", nil))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/metrics", nil))
	out := httptest.NewRecorder()
	promhttp.HandlerFor(reg, promhttp.HandlerOpts{}).ServeHTTP(out, httptest.NewRequest("GET", "/metrics", nil))
	body := out.Body.String()
	for _, want := range []string{
		`test_http_requests_total{method="GET",route="/quizzes/{id}",status="503"} 2`,
		`test_http_request_duration_seconds_count{method="GET",route="/quizzes/{id}"} 2`,
		`test_http_requests_total{method="other",route="unmatched",status="404"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(body, "private-") || strings.Contains(body, `route="/metrics"`) {
		t.Error("unexpected route label")
	}
}
