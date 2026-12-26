//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A replica whose registration of its endpoints fails serves nothing, and still serves nothing once
// a cause of its serving turns false. Under a hold that names catch-up, a replica whose connections
// all reach the listed build passes its start check and its hub check, gains its first sending
// connection, whose witness it stores before it registers its endpoints, and the flush of its
// endpoints' subscriptions fails once every endpoint is subscribed; the test holds the wait before
// the replica tries the registration again, which it asks for once the registration failed. Then,
// and again once a new dial of its pinned connection reaches a server whose build the hub check
// cannot read: member 0 lists no subscription of its endpoints or under $SRV.;
// $SRV.PING.envoy-catchup has no responder; its connections published no write but the store of
// its served marker and, up to the first of these moments, that witness, so no pull of the queue
// or of the owner retirements and no slot write; the collection pass that falls due is one it logs
// it does not start, since it serves nothing; and its health is unhealthy, naming the failed flush.
func TestAReplicaWhoseEndpointRegistrationFailsServesNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	failure := errors.New("the test fails the flush of the endpoints' subscriptions")
	var flushes atomic.Int64
	timers := newPassTimers()
	retries := newPassTimers()
	// The replica's clock stands still, so each collection pass, run or not, is followed by a wait
	// of the whole passEvery, which the run asks the hook for and waits on until the test fires it.
	base := time.Now()
	h := r.launchHub(t, heldRule(), all(announced(listedBuild)), replicaConfig{
		now:       func() time.Time { return base },
		passEvery: time.Millisecond,
		hooks: catchup.Hooks{
			PassTimer:         timers.hook,
			RegistrationTimer: retries.hook,
			EndpointsFlush: func(context.Context, func(context.Context) error) error {
				flushes.Add(1)
				return failure
			},
		},
	})
	testwait.Until(t, "the replica to report its registration failed", func() (listenerwire.Health, bool) {
		health := h.service.Health()
		return health, health.Status == listenerwire.HealthUnhealthy
	})
	if flushes.Load() == 0 {
		t.Fatalf("the replica is unhealthy with no flush of its endpoints through the test's hook, logging:\n%s", h.logs.String())
	}
	if retry := retries.next(t, "the wait before the failed registration is tried again"); retry.d != catchup.RegistrationRetryWait {
		t.Errorf("the replica waits %s before it tries its failed registration again, want %s", retry.d, catchup.RegistrationRetryWait)
	}
	wait := timers.next(t, "the collection's first timer")
	close(wait.resume)
	// The run logs a pass it does not start before it asks for the wait after it, so a timer asked
	// with no such line yet is a pass's hour mark.
	if strings.Count(h.logs.String(), catchup.PassSkippedLine) == 0 {
		t.Errorf("once its registration failed, the replica started a collection pass, which asked for its hour mark (%s):\n%s", wait.d, h.logs.String())
	}
	// A replica that serves nothing may store a witness to gain its first sending connection once its
	// start wait ends, and it registers its endpoints only once that witness stands, so the first
	// read past its launch holds one.
	h.requireServesNothingAfterAFailedRegistration(t, r, failure, "once its registration failed", native.CatchupWitnessSubject)

	after := len(h.hubChecks(t))
	replaced(h.pinned, unread)
	requireUnread(t, h.afterEvent(t, r, after, "pinned", unreadOn("pinned"), nil), "pinned")
	skipped := strings.Count(h.logs.String(), catchup.PassSkippedLine)
	wait.fired(t, "the collection's first timer")
	next := timers.next(t, "the collection's timer after the pass due once the hub check refused")
	close(next.resume)
	if strings.Count(h.logs.String(), catchup.PassSkippedLine) == skipped {
		t.Errorf("once its hub check refused after a failed registration, the replica started a collection pass, which asked for its hour mark (%s):\n%s", next.d, h.logs.String())
	}
	h.requireServesNothingAfterAFailedRegistration(t, r, failure, "once its hub check refused after a failed registration")
}

// A replica whose registration of its endpoints fails while every cause of its serving holds tries
// it again after RegistrationRetryWait, as often as one fails, with no cause turning false and no
// restart. The flush of its endpoints' subscriptions fails twice: before each new attempt, which the
// test lets go, the replica serves nothing and is unhealthy, naming the failed flush; once the third
// attempt's flush succeeds, member 0 lists catch-up's subscriptions, $SRV.PING.envoy-catchup is
// answered, the replica serves and it reports healthy.
func TestAReplicaRegistersItsEndpointsAgainWhileEveryCauseHolds(t *testing.T) {
	r := newRig(t, rigConfig{})
	failure := errors.New("the test fails the flush of the endpoints' subscriptions")
	var failing atomic.Int64
	failing.Store(2)
	retries := newPassTimers()
	h := r.launchHub(t, heldRule(), all(announced(listedBuild)), replicaConfig{
		hooks: catchup.Hooks{
			RegistrationTimer: retries.hook,
			EndpointsFlush: func(ctx context.Context, flush func(context.Context) error) error {
				if failing.Add(-1) >= 0 {
					return failure
				}
				return flush(ctx)
			},
		},
	})
	for attempt := 2; attempt <= 3; attempt++ {
		retry := retries.next(t, fmt.Sprintf("the wait before registration attempt %d", attempt))
		if retry.d != catchup.RegistrationRetryWait {
			t.Errorf("the replica waits %s before registration attempt %d, want %s", retry.d, attempt, catchup.RegistrationRetryWait)
		}
		h.requireServesNothingAfterAFailedRegistration(t, r, failure, fmt.Sprintf("before registration attempt %d", attempt), native.CatchupWitnessSubject)
		close(retry.resume)
		retry.fired(t, fmt.Sprintf("the wait before registration attempt %d", attempt))
	}
	testwait.Until(t, "the replica to report healthy once its third registration succeeded", func() (listenerwire.Health, bool) {
		health := h.service.Health()
		return health, health.Status == listenerwire.HealthHealthy
	})
	if !catchup.ServingForTest(h.service) {
		t.Error("the replica whose third registration succeeded does not serve")
	}
	if subs := catchupSubscriptions(t, r.cluster, 0); len(subs) == 0 {
		t.Errorf("once its third registration succeeded, member %s lists none of catch-up's subscriptions", r.cluster.Name(0))
	}
	if _, err := r.operator.RequestWithContext(testwait.Context(t), "$SRV.PING."+catchup.ServiceName, nil); err != nil {
		t.Errorf("once its third registration succeeded, $SRV.PING.%s answered %v, want an answer", catchup.ServiceName, err)
	}
	if got := failing.Load(); got != -1 {
		t.Errorf("the replica flushed its endpoints' subscriptions %d times, want 3", 2-got)
	}
}

// requireServesNothingAfterAFailedRegistration fails t unless the replica, whose registration of
// its endpoints failed with failure, serves nothing, when names the moment, once the server has
// read everything the replica's connections sent, the unsubscriptions of its stopped endpoints
// among them (since): member 0 lists no subscription of its endpoints or under $SRV.;
// $SRV.PING.envoy-catchup has no responder; its connections published no write since the test last
// read them but the store of its served marker and the writes on the subjects of allowed; and its
// health is unhealthy, naming failure.
func (h *hubReplica) requireServesNothingAfterAFailedRegistration(t *testing.T, r *rig, failure error, when string, allowed ...string) {
	t.Helper()
	var writes []string
	for _, subject := range startWrites(h.since(t)) {
		if subject != servedKeySubject && !slices.Contains(allowed, subject) {
			writes = append(writes, subject)
		}
	}
	if subs := catchupSubscriptions(t, r.cluster, 0); len(subs) > 0 {
		t.Errorf("%s, member %s lists the replica's subscriptions %v, want none of catch-up's", when, r.cluster.Name(0), subs)
	}
	if answer, err := r.operator.RequestWithContext(testwait.Context(t), "$SRV.PING."+catchup.ServiceName, nil); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Errorf("%s, $SRV.PING.%s answered %v (%v), want no responder", when, catchup.ServiceName, answer, err)
	}
	if len(writes) > 0 {
		t.Errorf("%s, the replica's connections published %v, want no write but its served marker's and those on %v", when, writes, allowed)
	}
	if health := h.service.Health(); health.Status != listenerwire.HealthUnhealthy || !strings.Contains(health.Error, failure.Error()) {
		t.Errorf("%s, the replica's health is %+v, want unhealthy naming %q", when, health, failure)
	}
}
