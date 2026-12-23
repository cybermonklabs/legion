package census

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func sourceRegistrations(source *listenerSource) map[string]session.Registration {
	source.mu.Lock()
	defer source.mu.Unlock()
	return maps.Clone(source.registrations)
}

func TestTheCensusSourceSnapshotsRegistrationsBeforeFollowingChanges(t *testing.T) {
	t.Parallel()
	client := bustest.HeldClient(t, testnats.URL(t))
	registry, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(client.Connection()), session.WithSessionReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := registry.Put("ses_census_source", session.SessionEntry{MachineID: "gke", AdmissionToken: token("a")}); err != nil {
		t.Fatal(err)
	}
	source := newListenerSource(registry, nil, machines)
	t.Cleanup(source.stop)
	if got := sourceRegistrations(source)["ses_census_source"]; got.AdmissionToken != token("a") {
		t.Fatalf("the initial registration snapshot holds %+v", got)
	}
	if err := registry.Put("ses_census_source", session.SessionEntry{MachineID: "envoy-hub", AdmissionToken: token("b")}); err != nil {
		t.Fatal(err)
	}
	if err := registry.RenewWithin(t.Context(), "ses_census_source", func(session.SessionEntry) bool { return true }, nil); err != nil {
		t.Fatal(err)
	}
	if got := sourceRegistrations(source)["ses_census_source"]; got.AdmissionToken != token("b") || got.MachineID != "envoy-hub" || got.UpdatedAt != got.WrittenAt {
		t.Fatalf("registration and renewal callbacks left %+v", got)
	}
	if err := registry.Delete(testwait.Context(t), "ses_census_source"); err != nil {
		t.Fatal(err)
	}
	if got := sourceRegistrations(source); len(got) != 0 {
		t.Fatalf("the delete callback left registrations %v", got)
	}
}

type callbackCache struct {
	rows          map[string]session.Registration
	change        func(string)
	lapse         func(string)
	deleted       func(string)
	afterSnapshot func()
}

func (*callbackCache) Observe(context.Context, time.Duration) (kvwatch.Observation, error) {
	return kvwatch.Observation{Generation: 1, CaughtUp: true}, nil
}
func (*callbackCache) Windows() (time.Duration, time.Duration) { return 5 * time.Minute, time.Hour }
func (c *callbackCache) OnChange(f func(string)) func() {
	c.change = f
	return func() { c.change = nil }
}
func (c *callbackCache) OnLapse(f func(string)) func() {
	c.lapse = f
	return func() { c.lapse = nil }
}
func (c *callbackCache) OnDelete(f func(string)) func() {
	c.deleted = f
	return func() { c.deleted = nil }
}
func (c *callbackCache) CachedRegistration(id string) (session.Registration, bool) {
	registration, found := c.rows[id]
	return registration, found
}
func (c *callbackCache) CopyRegistrations(into map[string]session.Registration) {
	clear(into)
	maps.Copy(into, c.rows)
	if c.afterSnapshot != nil {
		c.afterSnapshot()
	}
}

func TestRepeatedReorderedCallbacksMatchAFullScanOfTheFinalCache(t *testing.T) {
	t.Parallel()
	window := time.Unix(1000, 0)
	registration := func(tok, machine string) session.Registration {
		return session.Registration{AdmissionToken: token(tok), MachineID: machine, UpdatedAt: window.Add(time.Second).UnixMilli(), WrittenAt: window.Add(time.Second).UnixMilli()}
	}
	cache := &callbackCache{rows: map[string]session.Registration{"s": registration("a", "gke"), "gone": registration("b", "gke")}}
	source := newListenerSource(cache, nil, machines)
	defer source.stop()
	cache.rows["s"] = registration("b", "gke")
	cache.rows["s"] = registration("c", "gke")
	delete(cache.rows, "gone")
	cache.rows["joined"] = registration("d", "envoy-hub")
	cache.deleted("s")
	cache.change("joined")
	cache.lapse("s")
	cache.change("gone")
	cache.deleted("gone")
	cache.change("joined")
	cache.change("s")
	cache.lapse("gone")
	cache.deleted("s")
	cache.lapse("s")
	cache.change("gone")
	final := make(map[string]session.Registration)
	cache.CopyRegistrations(final)
	actual := sourceRegistrations(source)
	if !reflect.DeepEqual(actual, final) {
		t.Fatalf("callback view %v differs from the final cache %v", actual, final)
	}
	visit := func(rows map[string]session.Registration) visitor {
		return func(yield func(string, session.Registration, time.Time)) {
			for _, id := range []string{"s", "gone", "joined"} {
				yield(id, rows[id], window)
			}
		}
	}
	callbacks, scan := newPopulation(window.UnixNano(), nil, false), newPopulation(window.UnixNano(), nil, false)
	for _, at := range []uint64{0, live + 1} {
		got, absent, known := callbacks.reconcile(at, live, visit(actual))
		want, wantAbsent, wantKnown := scan.reconcile(at, live, visit(final))
		if !reflect.DeepEqual(got, want) || absent != wantAbsent || known != wantKnown {
			t.Fatalf("at %d callback state %v (%d of %d) differs from scan %v (%d of %d)", at, got, absent, known, want, wantAbsent, wantKnown)
		}
	}
}

// A change that lands while the initial snapshot is being read still reaches the source: its
// callbacks are registered before the snapshot, and the callback reads the newer row once the
// snapshot is stored.
func TestAChangeDuringTheInitialSnapshotIsNotMissed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := &callbackCache{rows: map[string]session.Registration{"s": {AdmissionToken: token("a")}}}
		cache.afterSnapshot = func() {
			cache.rows["s"] = session.Registration{AdmissionToken: token("b")}
			if change := cache.change; change != nil {
				go change("s")
			}
		}
		source := newListenerSource(cache, nil, machines)
		defer source.stop()
		synctest.Wait()
		if got := sourceRegistrations(source)["s"]; got.AdmissionToken != token("b") {
			t.Fatalf("the change during the snapshot was missed: %+v", got)
		}
	})
}

func TestCallbackMachineFactsSurviveRenewalAndDeletion(t *testing.T) {
	t.Parallel()
	window := time.Unix(1000, 0)
	cache := &callbackCache{rows: make(map[string]session.Registration)}
	source := newListenerSource(cache, nil, machines)
	defer source.stop()
	written := window.Add(time.Second).UnixMilli()
	cache.rows["third"] = session.Registration{AdmissionToken: token("a"), MachineID: "laptop", UpdatedAt: written, WrittenAt: written}
	cache.change("third")
	written++
	cache.rows["third"] = session.Registration{AdmissionToken: token("a"), MachineID: "laptop", UpdatedAt: written, WrittenAt: written}
	cache.change("third")
	delete(cache.rows, "third")
	cache.deleted("third")
	cache.change("third")
	seen := map[string]bool{}
	if older := source.writesSince(window.UnixNano(), func(machine string) { seen[machine] = true }); older || !seen[""] {
		t.Fatalf("the deleted registration's unexpected-machine fact was lost: %v, older build %v", seen, older)
	}
	if got := sourceRegistrations(source); len(got) != 0 {
		t.Fatalf("deletion left a cached registration: %v", got)
	}
}

// A session the listener's cache already holds when the census starts, its admission token long
// set, has its machine recorded at that first sight: no token change and no callback is needed,
// so one registration through a third machine keeps the window incomplete.
func TestASessionInTheFirstSnapshotHasItsMachineRecordedAtFirstSight(t *testing.T) {
	t.Parallel()
	window := time.Unix(1000, 0)
	written := window.Add(time.Second).UnixMilli()
	cache := &callbackCache{rows: map[string]session.Registration{
		"third":      {AdmissionToken: token("a"), MachineID: "laptop", UpdatedAt: written, WrittenAt: written},
		"configured": {AdmissionToken: token("b"), MachineID: "gke", UpdatedAt: written, WrittenAt: written},
	}}
	source := newListenerSource(cache, nil, machines)
	defer source.stop()
	seen := map[string]bool{}
	if older := source.writesSince(window.UnixNano(), func(machine string) { seen[machine] = true }); older || !seen[""] || !seen["gke"] {
		t.Fatalf("the first snapshot's machines read %v, older build %v; want the unexpected machine and gke", seen, older)
	}
}

type movingClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *movingClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *movingClock) advance(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(by)
}

type caughtUpSource struct{ *listenerSource }

func (caughtUpSource) observe(context.Context) (continuity, error) {
	return continuity{Sessions: 1, Known: 1, CaughtUp: true}, nil
}

// registerKnown stores sessionID's known-session record as its registration stores one: admitted
// first (session.KnownSessions.AdmitRegistration), then written at the admission's revision
// (RecordRegistrationWithin). No other write creates a record.
func registerKnown(t *testing.T, known *session.KnownSessions, sessionID string) {
	t.Helper()
	admission, err := known.AdmitRegistration(t.Context(), sessionID, "", nil, nil)
	if err != nil {
		t.Fatalf("admit %s's registration: %v", sessionID, err)
	}
	if err := known.RecordRegistrationWithin(t.Context(), admission, session.KnownSession{SessionID: sessionID}, nil); err != nil {
		t.Fatalf("record %s's registration: %v", sessionID, err)
	}
}

// The census's row bound counts only sessions whose known-session record the bucket can still
// hold, so a record the copy keeps past the retention, which the sweep has not dropped yet, gets
// no census row and no refresh of the row it had.
func TestACachedKnownRecordPastTheRetentionGetsNoCensusRow(t *testing.T) {
	for _, existingRow := range []bool{false, true} {
		t.Run(map[bool]string{false: "first write", true: "refresh"}[existingRow], func(t *testing.T) {
			t.Parallel()
			clock := &movingClock{at: time.Now()}
			client := bustest.HeldClient(t, testnats.URL(t))
			known, err := session.OpenKnownSessions(t.Context(), bustest.Fixture(client.Connection()), session.WithKnownSessionReplicas(1),
				session.WithKnownSessionClock(clock.Now), session.WithKnownSessionTimers(clocktest.New(clock.Now())),
				session.WithKnownSessionTouches(session.KnownSessionTouches{Ready: func(ctx context.Context) error {
					<-ctx.Done()
					return ctx.Err()
				}}))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(known.StopWatch)
			if err := known.WaitForCacheReady(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			registerKnown(t, known, "ses_lagging")
			clock.advance(time.Hour)
			registerKnown(t, known, "ses_kept")
			caughtUp(t, known)
			cache := &callbackCache{rows: map[string]session.Registration{
				"ses_lagging": {AdmissionToken: token("a"), MachineID: "gke"},
				"ses_kept":    {AdmissionToken: token("b"), MachineID: "gke"},
			}}
			source := newListenerSource(cache, known, machines)
			defer source.stop()
			var cached []string
			source.visit(func(id string, _ session.Registration, _ time.Time) { cached = append(cached, id) })
			if slices.Sort(cached); !slices.Equal(cached, []string{"ses_kept", "ses_lagging"}) {
				t.Fatalf("the known-session copy holds %v before the retention passes", cached)
			}
			store := &memoryStore{marks: make(map[string]storedMark), writes: make(map[string]int), age: 2 * time.Hour}
			p := New(metrics.New(), quietLog(), Config{Enabled: true, Machines: machines})
			p.store, p.source = store, caughtUpSource{source}
			if existingRow {
				p.step(t.Context())
				delete(store.writes, sessionKey("ses_lagging"))
				delete(store.writes, sessionKey("ses_kept"))
				for key, mark := range store.marks {
					mark.Written = time.Now().Add(-2 * time.Hour)
					store.marks[key], p.written[key] = mark, mark
				}
			}
			clock.advance(session.KnownSessionRetention - 30*time.Minute)
			if _, found := known.Get("ses_lagging"); found {
				t.Fatal("Get still answers the record past the retention")
			}
			if _, found := known.Get("ses_kept"); !found {
				t.Fatal("Get lost the record within the retention")
			}
			p.step(t.Context())
			if store.writes[sessionKey("ses_lagging")] != 0 || store.writes[sessionKey("ses_kept")] != 1 {
				t.Fatalf("census writes %v; want the record within the retention written and the lagging one left alone", store.writes)
			}
		})
	}
}
