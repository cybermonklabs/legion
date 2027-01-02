//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func DetailReach(t *testing.T, handler http.Handler, key string) string {
	t.Helper()
	_, reach := ReadIssuePart[model.IssueRouteReach](t, handler, key, "reach", "alice")
	return ReachText(reach.RouteStatus, reach.RouteHolder)
}

func HeldRosterListener(t *testing.T) (listener *envoytest.Envoy, calls *atomic.Int32, release func()) {
	t.Helper()
	calls = &atomic.Int32{}
	gate := make(chan struct{})
	session := envoytest.Live("ses-sre", "worker")
	session.Roles = []string{"sre"}
	listener = envoytest.New(t, session)
	listener.Before(func(ctx context.Context, call envoytest.Call) error {
		if call.Ask != envoytest.AskEverySession {
			return nil
		}
		calls.Add(1)
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	testcleanup.Add(t, release)
	return listener, calls, release
}

func AwaitCalls(t *testing.T, calls *atomic.Int32, want int32) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener to see %d calls (the calls it saw)", want), func() (int32, bool) {
		seen := calls.Load()
		return seen, seen >= want
	})
}
