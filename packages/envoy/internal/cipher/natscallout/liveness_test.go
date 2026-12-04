//go:build unix

package natscallout

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// livenessStatus is the status GET /livez answers for service, nil a broker with none.
func livenessStatus(service *Service) int {
	recorder := httptest.NewRecorder()
	Livez(func() *Service { return service }).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/livez", nil))
	return recorder.Code
}

// A broker that runs no auth service answers /livez 200: nothing of its can stall.
func TestLivezIsLiveWithNoService(t *testing.T) {
	t.Parallel()
	require.Equal(t, http.StatusOK, livenessStatus(nil))
}

// /livez answers 200 while the callout loop is turning, idle included, and 503 once it stops:
// here every decision slot is held by a decision that never returns, so no request can be
// decided, and the heartbeat, which beats only when it can take a slot, goes stale. The control
// is the same service idle, which stays live for as long as the stalled one takes to go stale.
func TestTheLivenessHandlerFailsWhileTheCalloutLoopIsStalled(t *testing.T) {
	// Not parallel: the idle heartbeat must stay within 200 ms on the wall clock.
	const bound = 200 * time.Millisecond
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)

	idle := startTuned(t, url, keys, Deps{}, Decide, replicaLiveness(20*time.Millisecond, bound), replicaSlots(1))
	time.Sleep(3 * bound)
	require.Equal(t, http.StatusOK, livenessStatus(idle), "an idle service read as stalled")

	release := make(chan struct{})
	stuck := func(context.Context, Deps, []config.NATSService, Request) (Decision, error) {
		<-release
		return Decision{}, nil
	}
	stalled := startTuned(t, url, keys, Deps{}, stuck, replicaLiveness(20*time.Millisecond, bound), replicaSlots(1))
	// Registered after startTuned's own Close, so it runs first: Close waits for the decision
	// it holds, which ends only here.
	t.Cleanup(func() { close(release) })
	idle.Close()
	a := newSession(t, "ses_stuck", 15*time.Minute)
	go func() { _, _ = connectSession(t, url, a, nil) }()
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the stalled service's liveness to fail", func() bool {
		return livenessStatus(stalled) == http.StatusServiceUnavailable
	})
}

// Close ends the heartbeat before it returns, so nothing of a closed replica runs on after it: a
// heartbeat that Close only signalled is still running, or ended unseen, when the next test starts.
func TestCloseEndsTheHeartbeatBeforeItReturns(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	service := startService(t, url, keys, Deps{}, Decide)
	service.Close()
	select {
	case <-service.beaten:
	default:
		t.Fatal("Close returned with the heartbeat still running")
	}
}
