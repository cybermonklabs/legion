//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func DetailReach(t *testing.T, handler http.Handler, key string) string {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"?include=reach", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	reach := DecodeBody[struct {
		Reach model.IssueRouteReach `json:"reach"`
	}](t, response).Reach
	return ReachText(reach.RouteStatus, reach.RouteHolder)
}

func HeldRosterListener(t *testing.T) (url string, calls *atomic.Int32, release func()) {
	t.Helper()
	calls = &atomic.Int32{}
	gate := make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		<-gate
		_, _ = w.Write([]byte(`[{"session_id":"ses-sre","title":"worker","roles":["sre"]}]`))
	}))
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	testcleanup.Add(t, listener.Close)
	testcleanup.Add(t, release)
	return listener.URL, calls, release
}

func AwaitCalls(t *testing.T, calls *atomic.Int32, want int32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener to see %d calls (the calls it saw)", want), func() (int32, bool) {
		seen := calls.Load()
		return seen, seen >= want
	})
}
