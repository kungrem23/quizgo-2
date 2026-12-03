package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestPercentile(t *testing.T) {
	values := []time.Duration{time.Millisecond, 2 * time.Millisecond, 3 * time.Millisecond, 4 * time.Millisecond, 5 * time.Millisecond}
	if got := percentile(values, 0.50); got != 3*time.Millisecond {
		t.Fatalf("p50 = %s, want 3ms", got)
	}
	if got := percentile(values, 0.95); got != 5*time.Millisecond {
		t.Fatalf("p95 = %s, want 5ms", got)
	}
	if got := percentile(values, 1); got != 5*time.Millisecond {
		t.Fatalf("max = %s, want 5ms", got)
	}
}

func TestFirstAnswersCountsOnlyNewMatchingAcknowledgements(t *testing.T) {
	for _, tc := range []struct {
		name, id  string
		duplicate bool
		wantAck   int64
	}{
		{"fresh", "answer-1", false, 1}, {"replayed", "answer-1", true, 0}, {"unrelated", "other", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer conn.CloseNow()
				var answer wireMessage
				if err := wsjson.Read(r.Context(), conn, &answer); err != nil {
					return
				}
				_ = write(r.Context(), conn, "command_accepted", tc.id, map[string]bool{"duplicate": tc.duplicate})
			}))
			defer server.Close()
			conn, err := connect(ctx, "ws"+strings.TrimPrefix(server.URL, "http"))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.CloseNow()
			measured := &measurements{}
			_, err = firstAnswers(ctx, []*loadConnection{{connection: conn, requestID: "answer-1"}}, 1, measured)
			if (err == nil) != (tc.wantAck == 1) || measured.commandsSent.Load() != 1 || measured.commandAcks.Load() != tc.wantAck || int64(len(measured.latencies)) != tc.wantAck {
				t.Fatalf("acks=%d samples=%d err=%v", measured.commandAcks.Load(), len(measured.latencies), err)
			}
		})
	}
}
