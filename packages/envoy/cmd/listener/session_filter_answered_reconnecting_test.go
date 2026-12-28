package main

import (
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const refusedFilterSession = "ses_filter_grant_refused"

func refuseSessionConsumerCreates(t *testing.T, rig *sessionConsumerRig, grant *testnats.NkeyGrant, allow []string) *sessionRewrites {
	t.Helper()
	rewrites := newSessionRewrites(rig.harness.sessions, clock.Real(), rig.deps.checkCounters.SessionConsumerRepairRewrites, rig.harness.config.logger)
	rig.deps.consumers.rewrites = rewrites
	rig.subscribe(t, consumerRegistration(refusedFilterSession, "epoch-1"))
	const added = "notifications.dispatch.issue.GRANTREFUSED.>"
	if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: refusedFilterSession, MachineID: "test-machine"}, []string{added}); err != nil {
		t.Fatalf("store %s on the session's row: %v", added, err)
	}
	grant.Grant(t, slices.DeleteFunc(slices.Clone(allow), func(subject string) bool { return slices.Contains(sessionConsumerCreates, subject) })...)
	return rewrites
}

var sessionConsumerCreates = []string{"$JS.API.CONSUMER.CREATE." + bus.Stream + ".*", "$JS.API.CONSUMER.CREATE." + bus.Stream + ".*.>"}

func consumerCreateDenied(err error) bool {
	return errors.Is(err, bus.ErrPublishDenied) && strings.Contains(err.Error(), "$JS.API.CONSUMER.CREATE."+bus.Stream+".")
}

func rewriteAsked(rewrites *sessionRewrites) bool {
	rewrites.mu.Lock()
	defer rewrites.mu.Unlock()
	return rewrites.idle != nil
}

func requireEndedOnTheFenceAlone(t *testing.T, what string, err error, rewrites *sessionRewrites) {
	t.Helper()
	if errors.Is(err, bus.ErrReconnecting) {
		t.Fatalf("%s answered %v, which reads as a wait for NATS (bus.ErrReconnecting), want the fence's own end (%v) alone: the server answered the update", what, err, errFilterNotWritten)
	}
	if !errors.Is(err, errFilterNotWritten) || errors.Is(err, bus.ErrConsumerNotGranted) {
		t.Fatalf("%s answered %v, want the fence's own end (%v) alone", what, err, errFilterNotWritten)
	}
	if rewriteAsked(rewrites) {
		t.Fatalf("%s asked a rewrite of %s, want none: the server answered the update", what, refusedFilterSession)
	}
}

//nolint:paralleltest // it sets bus.BeforeAnsweredStateReadForTest, which every bus call in the process that judges an error reads
func TestAFilterWriteTheGrantRefusesWhileNATSReconnectsEndsOnTheFenceAndAsksNoRewrite(t *testing.T) {
	seed, public := testnats.User(t)
	allow := natsgrant.Listener("test-machine").Publish
	grant := testnats.StartNkeyGranted(t, public, allow...)
	hold := testnats.StartHandshakeHold(t, grant.URL)
	credentials := bus.WithEnvironment(testnats.SeedOnly(seed))
	client, err := bus.ConnectOwningStream([]string{grant.URL}, heldClient(t, bus.WithReplicas(1), credentials)...)
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	t.Cleanup(client.Close)
	delivery := "filter-grant-reconnecting-" + t.Name()
	rig := newSessionConsumerRigWithConnections(t, client, grant.URL, hold.URL(),
		[]bus.ConnectOption{credentials}, []bus.ConnectOption{credentials, bus.WithName(delivery)})
	rewrites := refuseSessionConsumerCreates(t, rig, grant, allow)

	var selected atomic.Pointer[natsgo.Conn]
	var denial atomic.Pointer[error]
	var release atomic.Pointer[func()]
	restore := sync.OnceFunc(bus.BeforeAnsweredStateReadForTest(func(conn *natsgo.Conn, err error) {
		build, named := strings.CutPrefix(conn.Opts.Name, delivery+" ")
		if conn.Opts.Name != delivery && (!named || build == "" || strings.Contains(build, " ")) || !consumerCreateDenied(err) || !selected.CompareAndSwap(nil, conn) {
			return
		}
		denial.Store(&err)
		held := hold.HoldWriteLock(t, conn)
		release.Store(&held)
	}))
	t.Cleanup(restore)
	err = rig.deps.consumers.storedFilterWrite(testwait.Context(t), rig.deps.registry, rig.deps.sessions, refusedFilterSession, "the test's write")
	restore()
	conn, held := selected.Load(), release.Load()
	if conn == nil || held == nil {
		t.Fatalf("the filter write answered %v before the bus judged the grant's refusal of the consumer create by its connection's state, so nothing held that connection reconnecting", err)
	}
	t.Logf("the hook selected its own connection %q on the grant's refusal %v, and held its lock while the bus read its state", conn.Opts.Name, *denial.Load())
	(*held)()
	requireEndedOnTheFenceAlone(t, "the filter write whose update the grant refused while its connection read as reconnecting", err, rewrites)
}

func TestAFilterWriteTheGrantRefusesEndsOnTheFenceAndAsksNoRewriteUnderTheShippedSettings(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	allow := natsgrant.Listener("test-machine").Publish
	grant := testnats.StartNkeyGranted(t, public, allow...)
	credentials := bus.WithEnvironment(testnats.SeedOnly(seed))
	client, err := bus.ConnectOwningStream([]string{grant.URL}, bus.WithReplicas(1), credentials)
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessAt(t, client, time.Now, nil)
	delivery, err := connectSessionDelivery([]string{grant.URL},
		inactiveThresholdFor(harness.sessions, defaultSessionReapInterval, defaultSessionConsumerSweepInterval),
		client, harness.config.logger, credentials)
	if err != nil {
		t.Fatalf("the session-consumer connection did not open: %v", err)
	}
	t.Cleanup(delivery.close)
	delivery.relay = &recordingRelay{}
	awaitConsumerDeletesAtEnd(t, delivery)
	deps := &listenerDeps{client: client, registry: harness.registry, sessions: harness.sessions, consumers: delivery, delivery: &harness.config}
	mux := http.NewServeMux()
	registerV1Routes(mux, deps, "test-machine", harness.config.logger)
	rig := &sessionConsumerRig{harness: harness, deps: deps, mux: mux}
	rewrites := refuseSessionConsumerCreates(t, rig, grant, allow)

	err = delivery.storedFilterWrite(testwait.Context(t), deps.registry, deps.sessions, refusedFilterSession, "the test's write")
	requireEndedOnTheFenceAlone(t, "the filter write whose update the grant refused", err, rewrites)
	if !regexp.MustCompile(`Publish Violation - .*Subject "` + regexp.QuoteMeta("$JS.API.CONSUMER.CREATE."+bus.Stream+".")).MatchString(grant.Log()) {
		t.Fatalf("the filter write ended on the fence, but the server recorded no refusal of a consumer create on %s, so a failed interest read could have ended it:\n%s", bus.Stream, grant.Log())
	}
}
