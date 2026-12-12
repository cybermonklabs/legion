//go:build e2e

package daemon

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRankGateObservesCancellation(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"bands":[]}`))
	}))
	t.Cleanup(upstream.Close)
	proxy := newRankProxy(t, upstream.URL, nil)
	for _, canceled := range []bool{true, false} {
		t.Run(map[bool]string{true: "canceled request", false: "live request"}[canceled], func(t *testing.T) {
			gate := proxy.hold(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, proxy.url+"/api/v1/projects/TEST/delivery-rank", nil)
			if err != nil {
				t.Fatal(err)
			}
			result := make(chan error, 1)
			go func() {
				response, err := http.DefaultClient.Do(request)
				if response != nil {
					response.Body.Close()
				}
				result <- err
			}()
			select {
			case <-gate.arrived:
			case <-time.After(5 * time.Second):
				t.Fatal("rank response did not reach the gate")
			}
			if canceled {
				cancel()
			} else {
				gate.open()
			}
			select {
			case err := <-gate.completed:
				if canceled && !errors.Is(err, context.Canceled) {
					t.Fatalf("gate result = %v, want cancellation", err)
				}
				if !canceled && err != nil {
					t.Fatalf("live gate result = %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("gate did not report its outcome")
			}
			if err := <-result; !canceled && err != nil {
				t.Fatalf("forwarded request failed: %v", err)
			}
		})
	}
}
