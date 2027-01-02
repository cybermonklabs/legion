package e2e

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestPacingAndRateLimitOnSplitGateway(t *testing.T) {
	var mu sync.Mutex
	var sent []time.Time
	var modelHost string
	r := newConfiguredRig(t, apart, rigOptions{wrapModel: func(upstream string) string {
		target, err := url.Parse(upstream)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(target)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			mu.Lock()
			sent = append(sent, time.Now())
			attempt := len(sent)
			mu.Unlock()
			if attempt == 1 {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			proxy.ServeHTTP(w, req)
		}))
		t.Cleanup(server.Close)
		endpoint, err := url.Parse(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		modelHost = endpoint.Host
		return server.URL
	}})
	r.harnessConfig = r.file("quotas.yaml", fmt.Sprintf(`harness:
  model_quotas: [{host: %q, model: mock-model, tokens_per_minute: 8000}]
`, modelHost))
	r.driverArgs = append(r.driverArgs, "--output-tokens", "100")
	r.startAll()
	c := r.dial()
	sid := r.session(c)
	seeded := time.Now()
	if delay, err := r.log.ReservePace(r.ctx, modelHost, "mock-model", 62); err != nil || delay <= time.Second {
		t.Fatalf("seed quota debt: delay=%s, error=%v", delay, err)
	}
	end := c.prompt(sid, "shared quota and provider retry", "paced").wait(t, 15*time.Second)
	if end.Code != string(event.CodeDone) {
		t.Fatalf("turn ended %+v", end)
	}
	mu.Lock()
	got := slices.Clone(sent)
	mu.Unlock()
	if len(got) != 2 || got[0].Sub(seeded) < 1900*time.Millisecond || got[1].Sub(got[0]) < 1950*time.Millisecond {
		t.Fatalf("wire send times %v from debt at %v; want two sends, each after its wait", got, seeded)
	}
	for _, reason := range []string{"pacer", "rate_limited"} {
		testwait.Eventually(t, "the client to see "+reason, func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return slices.ContainsFunc(c.updates, func(n acp.SessionNotification) bool {
				var w legionacp.Wait
				return n.SessionId == acp.SessionId(sid.String()) && n.Meta.Get(legionacp.KeyWait, &w) == nil &&
					w.Turn == end.Turn && w.Reason == reason && !w.Until.IsZero()
			})
		})
	}
}
