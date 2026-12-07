package main

import (
	"reflect"
	"testing"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

// storeOpeningRig is one case of TestTheRigsStopTheWatchersOfTheStoresTheyOpen: name is the call
// open makes, helpers is each helper of this package's tests that opens a store (store.Open,
// cistore.Open, session.OpenSessionRegistry, session.OpenKnownSessions) and hands it back through
// that call, and open makes the call and answers every store those helpers handed back.
type storeOpeningRig struct {
	name    string
	helpers []string
	open    func(t *testing.T) []any
}

// storeOpeningRigs runs every helper of this package's tests that opens a store and hands it to
// its caller, each as its callers run it. TestEveryStoreAListenerTestOpensStopsItsWatchers reads
// the helpers named here: a store one of them hands back is checked here, and every other open
// must register the stop of its store's watchers itself. A helper that hands back none of the
// stores it opens is not here, since this check reads only what a helper hands back.
var storeOpeningRigs = []storeOpeningRig{
	{name: "newListenerDeliveryHarness", helpers: []string{"newListenerDeliveryHarnessWith"}, open: func(t *testing.T) []any {
		harness := newListenerDeliveryHarness(t)
		return []any{harness.registry, harness.sessions}
	}},
	{name: "setupSessionsTest", helpers: []string{"setupSessionsTestOn"}, open: func(t *testing.T) []any {
		registry, sessions := setupSessionsTest(t, map[string][]string{"ses_watched": nil}, []string{"ses_watched"})
		return []any{registry, sessions}
	}},
	{name: "trailingListeners", helpers: []string{"trailingListenersOn"}, open: func(t *testing.T) []any {
		claimant, observer := trailingListeners(t)
		return []any{claimant.registry, claimant.sessions, observer.registry, observer.sessions}
	}},
	{name: "newRecipientRig and watchCopiesOn", helpers: []string{"newListenerDeliveryHarnessWith", "openKnownSessionsOn"}, open: func(t *testing.T) []any {
		rig := newRecipientRig(t)
		rig.watchCopiesOn(t, &listenerClock{now: time.Now()})
		return []any{rig.harness.registry, rig.harness.sessions, rig.known}
	}},
	{name: "newListRig", helpers: []string{"newListRig"}, open: func(t *testing.T) []any {
		rig := newListRig(t, listRigOptions{})
		return []any{rig.registry, rig.sessions}
	}},
	{name: "answeredSessionStores", helpers: []string{"answeredSessionStores"}, open: func(t *testing.T) []any {
		registry, sessions := answeredSessionStores(t)
		return []any{registry, sessions}
	}},
	{name: "healthzRoleViewRig", helpers: []string{"healthzRoleViewRig"}, open: func(t *testing.T) []any {
		_, registry, _ := healthzRoleViewRig(t, "listener-watcher-stop")
		return []any{registry}
	}},
	{name: "heldSessionStores", helpers: []string{"heldSessionStores"}, open: func(t *testing.T) []any {
		registry, sessions := heldSessionStores(t)
		return []any{registry, sessions}
	}},
	{name: "newBrokerRigWith", helpers: []string{"newBrokerRigWith"}, open: func(t *testing.T) []any {
		rig := newBrokerRigWith(t)
		return []any{rig.deps.registry, rig.deps.sessions}
	}},
	{name: "newGrantGuardRig", helpers: []string{"newGrantGuardRig"}, open: func(t *testing.T) []any {
		rig := newGrantGuardRig(t)
		return []any{rig.deps.registry, rig.deps.sessions}
	}},
	{name: "newHandoffRig", helpers: []string{"newHandoffRig"}, open: func(t *testing.T) []any {
		rig := newHandoffRig(t, 0)
		return []any{rig.deps.registry, rig.sessions}
	}},
	{name: "newLegionListener", helpers: []string{"newLegionListener"}, open: func(t *testing.T) []any {
		listener := newLegionListener(t, setupPublishTestClient(t))
		return []any{listener.deps.sessions}
	}},
	{name: "newPromptSessionConsumerRig", helpers: []string{"newPromptSessionConsumerRig"}, open: func(t *testing.T) []any {
		url := testnats.URL(t)
		rig := newPromptSessionConsumerRig(t, url, url)
		return []any{rig.harness.registry, rig.harness.sessions}
	}},
	{name: "newRoleClaimRetryRig", helpers: []string{"newRoleClaimRetryRig"}, open: func(t *testing.T) []any {
		rig := newRoleClaimRetryRig(t)
		return []any{rig.registry, rig.sessions, rig.outside}
	}},
	{name: "newSessionConsumerReapRig", helpers: []string{"newSessionConsumerReapRig"}, open: func(t *testing.T) []any {
		rig := newSessionConsumerReapRig(t)
		return []any{rig.deps.registry, rig.sessions}
	}},
	{name: "openHealthzDeps", helpers: []string{"openHealthzDeps"}, open: func(t *testing.T) []any {
		deps := openHealthzDeps(t, setupPublishTestClient(t), "listener-watcher-stop", func(msg *natsgo.Msg) { _ = msg.Ack() })
		return []any{deps.registry, deps.sessions}
	}},
	{name: "openInterestRegistryAlone", helpers: []string{"openInterestRegistryAlone"}, open: func(t *testing.T) []any {
		registry, _ := openInterestRegistryAlone(t, setupPublishTestClient(t))
		return []any{registry}
	}},
	{name: "openOwningStreamRegistry", helpers: []string{"openOwningStreamRegistry"}, open: func(t *testing.T) []any {
		_, sessions := openOwningStreamRegistry(t, "the watched registry")
		return []any{sessions}
	}},
	{name: "openRouteTestRegistries", helpers: []string{"openRouteTestRegistries"}, open: func(t *testing.T) []any {
		registry, sessions := openRouteTestRegistries(t, setupPublishTestClient(t))
		return []any{registry, sessions}
	}},
	{name: "registrationViewDeps", helpers: []string{"registrationViewDeps"}, open: func(t *testing.T) []any {
		deps := registrationViewDeps(t)
		return []any{deps.registry, deps.sessions}
	}},
	{name: "setupAdminTestRegistry", helpers: []string{"setupAdminTestRegistry"}, open: func(t *testing.T) []any {
		return []any{setupAdminTestRegistry(t, nil)}
	}},
	{name: "setupInterestLastSeenTest", helpers: []string{"setupInterestLastSeenTest"}, open: func(t *testing.T) []any {
		registry, sessions := setupInterestLastSeenTest(t, nil)
		return []any{registry, sessions}
	}},
	{name: "stalledSessionsRigOn", helpers: []string{"stalledSessionsRigOn"}, open: func(t *testing.T) []any {
		deps, _ := stalledSessionsRigOn(t, testnats.URL(t))
		return []any{deps.registry, deps.sessions}
	}},
	{name: "unreadRegistry", helpers: []string{"unreadRegistry"}, open: func(t *testing.T) []any {
		return []any{unreadRegistry(t, setupPublishTestClient(t), &listenerClock{now: time.Now()})}
	}},
}

// A helper that opens a store stops the store's cache watchers when the test that opened it ends.
// A watcher left running outlives its test on a connection that test closed: it reads its bucket
// again every rereadDelay (kvwatch, 5 s), each read failing on the closed connection, and logs an
// ERROR that it was not repaired once a minute, for the rest of the binary. Before this check the
// package's tests left about 1,750 of them running, each one load that every later test of the
// binary ran beside, and an ERROR line in whichever test's output its minute fell.
//
// Each case of storeOpeningRigs runs its helpers in a subtest of its own and reads the watchers
// once that subtest has returned, after its cleanups: every watcher of every store the helpers
// handed back must be stopped by then (kvwatch.Watcher.Stop). A watcher a helper swapped in is
// read from the store's own field, so the swap's replacement is the one checked (replaceWatcher).
// The cases run beside each other, each reading only the stores its own subtest opened, and a
// failure numbers the store in the order its case hands them back.
func TestTheRigsStopTheWatchersOfTheStoresTheyOpen(t *testing.T) {
	t.Parallel()
	for _, rig := range storeOpeningRigs {
		t.Run(rig.name, func(t *testing.T) {
			t.Parallel()
			var stores []any
			t.Run("open", func(t *testing.T) { stores = rig.open(t) })
			if len(stores) == 0 {
				t.Fatalf("%s opened no store this check could read", rig.name)
			}
			for i, owner := range stores {
				for field, watcher := range storeWatchers(t, owner) {
					if !watcherStopped(watcher) {
						t.Errorf("%s left the watcher in the %s field of its %T (store %d) running after its test ended", rig.name, field, owner, i+1)
					}
				}
			}
		})
	}
}

// storeWatchers is each cache watcher owner keeps, by the name of the field that holds it: a
// *store.Registry's interest and role claim watchers, a *session.SessionRegistry's and a
// *session.KnownSessions's one. The fields are unexported, so they are read as replaceWatcher reads
// them.
func storeWatchers(t *testing.T, owner any) map[string]*kvwatch.Watcher {
	t.Helper()
	var fields []string
	switch owner.(type) {
	case *store.Registry:
		fields = []string{"watcher", "roleWatcher"}
	case *session.SessionRegistry, *session.KnownSessions:
		fields = []string{"watcher"}
	default:
		t.Fatalf("storeWatchers does not know the watchers of a %T", owner)
	}
	watchers := map[string]*kvwatch.Watcher{}
	for _, name := range fields {
		field := reflect.ValueOf(owner).Elem().FieldByName(name)
		watcher := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(*kvwatch.Watcher)
		if watcher == nil {
			t.Fatalf("the %T holds no %s", owner, name)
		}
		watchers[name] = watcher
	}
	return watchers
}

// watcherStopped reports whether w was stopped (kvwatch.Watcher.Stop), reading its unexported
// field. The caller reads it after the test that stopped it has returned, so nothing writes it then.
func watcherStopped(w *kvwatch.Watcher) bool {
	field := reflect.ValueOf(w).Elem().FieldByName("stopped")
	return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Bool()
}
