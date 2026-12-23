package main

// What the listener keeps of each session's last full registration, and what drops it: each way a
// session leaves, each registration that does not answer 200, and an entry write that fails on
// either path, after which the role grant guard still holds.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// requireRegistrationMemory fails the row unless the memory of full registrations of rig's
// listener holds want sessions now (registrationMemorySize).
func requireRegistrationMemory(t *testing.T, rig *causeRig, want int, what string) {
	t.Helper()
	if got := rig.deps.registrationMemorySize(); got != want {
		t.Errorf("%s: the listener's memory of full registrations holds %d sessions, want %d", what, got, want)
	}
}

// awaitRegistrationMemory waits until the memory of full registrations of rig's listener holds want
// sessions: a drop a session's leave makes runs where the registry tells the listener of the change
// (session.SessionRegistry.OnChange), off the goroutine that made it.
func awaitRegistrationMemory(t *testing.T, rig *causeRig, want int, what string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener's memory of full registrations to hold %d sessions once %s", want, what), func() (int, bool) {
		got := rig.deps.registrationMemorySize()
		return got, got == want
	})
}

func TestASharedReservationDoesNotInvalidateItsOwnRegistration(t *testing.T) {
	t.Parallel()
	c := newHeartbeatCase(t, causeRigConfig{})
	const id, machine = "ses_pending_registration_memory", "test-machine"
	d := c.a.deps
	d.initRegistrationMemory(machine)
	memory := &d.consumers.registrations
	generation := memory.begin(id)
	t.Cleanup(func() { memory.mark(id) })

	// The watcher can report the first-registration placeholder after this listener
	// has started retaining the result of its full path.
	_, revision, err := d.sessions.ReserveRegistration(t.Context(), id, session.SessionEntry{MachineID: machine, AdmissionToken: "reservation"}, nil, nil)
	if err != nil || revision == 0 {
		t.Fatalf("reserve %s: revision %d, error %v", id, revision, err)
	}
	if _, err := d.sessions.Get(id); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("placeholder appeared as a session: %v", err)
	}
	d.observeRegistrationEntry(machine, id)
	memory.finish(id, generation, &keptRegistration{})
	if kept, got := memory.get(id); kept == nil || got != generation {
		t.Fatalf("own reservation invalidated generation %d: generation %d, kept %v", generation, got, kept != nil)
	}

	// An actual departure still invalidates the memory.
	if err := d.sessions.ReleaseEdgeBinding(t.Context(), id, revision, nil); err != nil {
		t.Fatal(err)
	}
	awaitRegistrationMemory(t, c.a, 0, "the reservation was released")
}

// errEntryWritePlanted is what a planted failure of an entry write answers.
var errEntryWritePlanted = errors.New("an entry write the row planted to fail")

// memoryRow is one row of TestTheRegistrationMemoryDropsEachSessionThatLeaves: rig A answers the
// session's heartbeats and holds its machine's durable binding, its session handle sees each write
// it sends (entries), its routes are on a fake the row moves (bounds), and it keeps the session.
type memoryRow struct {
	*causeCase
	s       *causeSession
	entries *bucketWriteProbe
	bounds  *routeBounds
}

func newMemoryRow(t *testing.T, name string) *memoryRow {
	t.Helper()
	entries := &bucketWriteProbe{}
	c := newHeartbeatCase(t, causeRigConfig{sessionOptions: []session.SessionRegistryOption{session.WithSessionBucketWrap(entries.wrap)}})
	r := &memoryRow{causeCase: c, entries: entries, bounds: newRouteBounds(c.a.deps)}
	r.s = newCauseSession(t, "memory_"+name, "notifications.team.memory")
	c.keep(t, r.s)
	requireRegistrationMemory(t, c.a, 1, "a full registration answered 200 and the heartbeat after it found it kept")
	return r
}

// TestTheRegistrationMemoryDropsEachSessionThatLeaves holds what the listener keeps of each
// session's last full registration to the sessions still registered with it, read through
// registrationMemorySize, which counts every session the memory holds a registration or a
// registration's generation for. In each row a session registers in full and its next heartbeat
// finds it kept, and the memory holds that one session; then the session leaves - a clean stop,
// the session reaper's delete, a lapse of its entry, an entry another machine wrote, the reset of
// the session bucket - and the memory holds none. A registration the listener refuses, and one
// whose entry write did not answer or failed, on the unchanged path or the full path, leaves none
// either; after an entry write that failed or did not answer, the next registration takes the full
// path and is answered 200, so the session's lock was released, and the memory holds the session
// again.
func TestTheRegistrationMemoryDropsEachSessionThatLeaves(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"CleanStop", memoryRowCleanStop},
		{"SessionReaper", memoryRowReap},
		{"EntryLapse", memoryRowLapse},
		{"EntryFromAnotherMachine", memoryRowOtherMachine},
		{"SessionBucketReset", memoryRowBucketReset},
		{"RefusedRegistration", memoryRowRefused},
		{"UnansweredEntryWrite", memoryRowUnanswered},
		{"FailedEntryWrite", memoryRowFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func memoryRowCleanStop(t *testing.T) {
	r := newMemoryRow(t, "stop")
	stopSession(t, r.a.mux, r.s.id, "")
	if !r.a.deps.consumers.deletes.wait(testwait.Context(t)) {
		t.Fatalf("the consumer delete after the clean stop of %s did not end", r.s.id)
	}
	if _, err := r.a.harness.sessions.Get(r.s.id); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the plant did not take: after the clean stop the entry of %s reads %v, want none", r.s.id, err)
	}
	awaitRegistrationMemory(t, r.a, 0, "the session stopped cleanly")
}

func memoryRowReap(t *testing.T) {
	r := newMemoryRow(t, "reap")
	live, horizon := r.a.harness.sessions.Windows()
	r.a.harness.sessionClock.Advance(live + horizon + time.Millisecond)
	delivery := r.a.deps.consumers
	reaped := r.a.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{
		DeleteConsumer: func(ctx context.Context, sessionID string) { delivery.deleteConsumer(ctx, r.a.deps, sessionID, nil) },
	})
	if _, err := r.a.harness.sessions.Get(r.s.id); reaped == 0 || !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the plant did not take: the reaper reaped %d sessions and the entry of %s reads %v, want it reaped", reaped, r.s.id, err)
	}
	awaitRegistrationMemory(t, r.a, 0, "the session reaper deleted the session's entry")
}

func memoryRowLapse(t *testing.T) {
	r := newMemoryRow(t, "lapse")
	// The entry's deadline is a TTL past the moment the stream stored it, on the server's clock,
	// which the registry's fake started beside: an hour more is past it however long the row took.
	r.a.harness.sessionClock.Advance(r.a.harness.sessions.TTL() + time.Hour)
	r.a.harness.sessions.PruneLapsed()
	if _, err := r.a.harness.sessions.Get(r.s.id); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the plant did not take: past the bucket's age the entry of %s reads %v, want it lapsed", r.s.id, err)
	}
	awaitRegistrationMemory(t, r.a, 0, "the session's entry lapsed")
}

func memoryRowOtherMachine(t *testing.T) {
	const other = "memory-other-machine"
	r := newMemoryRow(t, "machine")
	b := r.second(t, causeRigConfig{})
	if err := b.harness.sessions.Put(r.s.id, session.SessionEntry{MachineID: other, SelfSubscribed: true}); err != nil {
		t.Fatalf("write the entry of %s from another machine: %v", r.s.id, err)
	}
	testwait.Eventually(t, "the answering listener's copy to hold the entry another machine wrote", func() bool {
		entry, err := r.a.harness.sessions.Get(r.s.id)
		return err == nil && entry.MachineID == other
	})
	awaitRegistrationMemory(t, r.a, 0, "another machine wrote the session's entry")
}

func memoryRowBucketReset(t *testing.T) {
	r := newMemoryRow(t, "reset")
	js := r.js(t)
	info, err := js.StreamInfo("KV_" + bus.SessionBucket)
	if err != nil {
		t.Fatalf("read the session bucket's stream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{
		Bucket:   bus.SessionBucket,
		TTL:      info.Config.MaxAge,
		History:  uint8(info.Config.MaxMsgsPerSubject),
		Replicas: 1,
		Storage:  natsgo.FileStorage,
	})
	testwait.Eventually(t, "the answering listener's copy of the session bucket to be reset", func() bool {
		_, err := r.a.harness.sessions.Get(r.s.id)
		return errors.Is(err, natsgo.ErrKeyNotFound)
	})
	awaitRegistrationMemory(t, r.a, 0, "the session bucket was reset")
}

func memoryRowRefused(t *testing.T) {
	r := newMemoryRow(t, "refused")
	refused := r.s.body.with("delivery", map[string]any{"consumer": false})
	r.registerBody(t, r.s, refused, "a registration the listener refuses, from a client that asks for no consumer and reads no relay frame it did not ask for",
		causeWant{path: causeFull, status: http.StatusConflict, reason: deliveryReasonNotRequested})
	requireRegistrationMemory(t, r.a, 0, "a refused registration of the kept session")
	fresh := newCauseSession(t, "memory_refused_first", "notifications.team.memory")
	r.registerBody(t, fresh, fresh.body.with("delivery", map[string]any{"consumer": false}), "the first registration of another session, which the listener refuses",
		causeWant{path: causeFull, status: http.StatusConflict, reason: deliveryReasonNotRequested})
	requireRegistrationMemory(t, r.a, 0, "a refused first registration of a session never kept")
	r.fullThenUnchanged(t, r.s, "a refused registration, which kept nothing")
	requireRegistrationMemory(t, r.a, 1, "the kept session's full registration after the refusal")
}

// unansweredEntryWrite sends the session's registration of body on rig A with its next entry write
// held until the route's budget has ended on the route's fake, so bus.BoundedOn answers the write
// unanswered, and then failed before it is sent, so nothing lands; want is required of it by
// registerOnWire's two oracles.
func (r *memoryRow) unansweredEntryWrite(t *testing.T, body causeBody, what string, want causeWant) {
	t.Helper()
	reached, released := make(chan struct{}), make(chan struct{})
	var armed, held atomic.Bool
	armed.Store(true)
	writesBefore := r.entries.writes.Load()
	bound := testwait.Context(t)
	r.entries.beforeUpdate = func(key string) {
		if key == r.s.id && armed.CompareAndSwap(true, false) {
			held.Store(true)
			close(reached)
			select {
			case <-released:
			case <-bound.Done():
			}
		}
	}
	r.entries.beforeSend = func(_, key string) error {
		if key == r.s.id && held.CompareAndSwap(true, false) {
			return errEntryWritePlanted
		}
		return nil
	}
	defer func() { r.entries.beforeUpdate, r.entries.beforeSend = nil, nil }()
	started := r.bounds.Now()
	encoded := r.s.encoded(t, body)
	registerOnWire(t, r.wire, r.a.sessionConsumerRig, r.a.met, r.s, what, want, func() *httptest.ResponseRecorder {
		call := sendAsync(r.a, http.MethodPost, "/v1/interests/subscribe", encoded)
		if closedFirst(t, "the registration's entry write to be held", reached, call.done) {
			r.bounds.Set(started.Add(listenerSendRequestBudget))
		} else {
			t.Errorf("the plant did not take: %s sent no entry write", what)
		}
		close(released)
		testwait.Receive(t, what+" to be answered", call.done)
		return call.recorder
	})
	testwait.Eventually(t, "the held entry write to return before its callbacks are changed", func() bool {
		return r.entries.writes.Load() > writesBefore
	})
}

func memoryRowUnanswered(t *testing.T) {
	r := newMemoryRow(t, "unanswered")
	r.unansweredEntryWrite(t, r.s.body, "the unchanged heartbeat whose entry write did not answer",
		causeWant{path: causeUnchanged, status: http.StatusServiceUnavailable})
	awaitRegistrationMemory(t, r.a, 0, "the unchanged heartbeat's entry write did not answer")
	r.register(t, r.s, "the registration after the unchanged heartbeat's unanswered entry write", wantFullPath)
	requireRegistrationMemory(t, r.a, 1, "the full registration after the unanswered entry write")

	changed := r.s.body.with("title", "a session whose full registration's entry write does not answer")
	r.unansweredEntryWrite(t, changed, "the full registration whose entry write did not answer",
		causeWant{path: causeFull, status: http.StatusServiceUnavailable})
	awaitRegistrationMemory(t, r.a, 0, "the full registration's entry write did not answer")
	r.s.body = changed
	r.fullThenUnchanged(t, r.s, "the full registration's unanswered entry write")
	requireRegistrationMemory(t, r.a, 1, "the full registration after the unanswered entry write")
}

func memoryRowFailed(t *testing.T) {
	r := newMemoryRow(t, "failed")
	var failed atomic.Bool
	r.entries.beforeSend = func(kind, key string) error {
		if kind == "Update" && key == r.s.id && failed.CompareAndSwap(false, true) {
			return errEntryWritePlanted
		}
		return nil
	}
	r.register(t, r.s, "the unchanged heartbeat whose entry write failed", causeWant{path: causeUnchanged, status: http.StatusServiceUnavailable})
	r.entries.beforeSend = nil
	if !failed.Load() {
		t.Fatalf("the plant did not take: the heartbeat sent no entry write of %s", r.s.id)
	}
	requireRegistrationMemory(t, r.a, 0, "the unchanged heartbeat's entry write failed")
	r.register(t, r.s, "the registration after the failed entry write, which needs the session's lock", wantFullPath)
	requireRegistrationMemory(t, r.a, 1, "the full registration after the failed entry write")
	r.register(t, r.s, "the heartbeat after that full registration", wantUnchangedPath)
}

// guardSession is a session of TestAnUnchangedEntryWriteFailureKeepsTheRoleGrantGuard: one whose
// process holds role, through registrations that each name that process.
type guardSession struct {
	*causeSession
	role string
}

// claimFor has s's process claim its role on rig A, and waits for the role claim copy to name s.
func claimFor(t *testing.T, c *causeCase, s guardSession) {
	t.Helper()
	c.a.postOK(t, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"client_instance_id":%q}`, s.id, s.role, holdingProcess))
	testwait.Until(t, fmt.Sprintf("the claim of %s to reach the role claim copy", s.role), func() (string, bool) {
		held, err := c.a.harness.registry.RolesHeldBy(s.id)
		return fmt.Sprintf("%s holds %v (%v)", s.id, held, err), err == nil && slices.Contains(held, store.RoleClaimKeyOf(s.role))
	})
}

// ageRoleClaimBy stamps role's claim as claimed and renewed age before now, the moment the
// registry's clock reads (the wall clock in a cause rig), so the claim's own renewal keeps it no
// longer and only the grant guard does.
func ageRoleClaimBy(t *testing.T, client *bus.Client, role string, age time.Duration) {
	t.Helper()
	roles, err := client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	key := store.RoleClaimKeyOf(role)
	entry, err := roles.Get(key)
	if err != nil {
		t.Fatalf("read %s's claim: %v", role, err)
	}
	claim, err := store.DecodeRoleClaim(entry.Value())
	if err != nil {
		t.Fatalf("decode %s's claim: %v", role, err)
	}
	aged := time.Now().Add(-age).UnixMilli()
	claim.ClaimedAt, claim.RenewedAt = aged, aged
	record, err := json.Marshal(claim)
	if err != nil {
		t.Fatalf("encode %s's aged claim: %v", role, err)
	}
	if _, err := roles.Update(key, record, entry.Revision()); err != nil {
		t.Fatalf("store %s's aged claim: %v", role, err)
	}
}

// TestAnUnchangedEntryWriteFailureKeepsTheRoleGrantGuard fails the entry write of a session holding
// a role on each path: one session's heartbeat that finds it kept, on the unchanged path, and
// another's registration after its claim moved its interest row, on the full path. Each is answered
// 503 and records a failed renewal of the session's role (store.Registry.RecordRenewalFailures),
// and while that record stands, with the claim's own renewal older than the live window, a second
// process of each session that asks for the role softly is refused by the grant guard
// (roleOwnSessionVerdict) with the same 409, naming the claimant's own session as the holder and
// the failed renewal as why, and the claim stays its holder's.
//
// The interest and role registry reads one fixed moment, the one the row began at
// (store.WithClock), so both failed renewals are recorded at the same instant and the two
// refusals, which name that instant, can be compared whole. The session registry, the known-session
// store and the routes keep their own clocks.
func TestAnUnchangedEntryWriteFailureKeepsTheRoleGrantGuard(t *testing.T) {
	t.Parallel()
	entries := &bucketWriteProbe{}
	began := time.Now()
	c := newHeartbeatCase(t, causeRigConfig{
		storeOptions:   []store.OpenOption{store.WithClock(func() time.Time { return began })},
		sessionOptions: []session.SessionRegistryOption{session.WithSessionBucketWrap(entries.wrap)},
	})
	failNext := func(sessionID string) *atomic.Bool {
		var failed atomic.Bool
		entries.beforeSend = func(kind, key string) error {
			if kind == "Update" && key == sessionID && failed.CompareAndSwap(false, true) {
				return errEntryWritePlanted
			}
			return nil
		}
		return &failed
	}

	unchanged := guardSession{newCauseSession(t, "guard_unchanged", "notifications.team.guard"), "guard-unchanged-role"}
	unchanged.body = unchanged.body.with("client_instance_id", holdingProcess)
	c.register(t, unchanged.causeSession, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{unchanged.id})
	claimFor(t, c, unchanged)
	c.fullThenUnchanged(t, unchanged.causeSession, "the session's claim of "+unchanged.role)
	failed := failNext(unchanged.id)
	c.register(t, unchanged.causeSession, "the unchanged heartbeat whose entry write failed", causeWant{path: causeUnchanged, status: http.StatusServiceUnavailable})
	entries.beforeSend = nil
	if !failed.Load() {
		t.Fatalf("the plant did not take: the heartbeat of %s sent no entry write", unchanged.id)
	}

	full := guardSession{newCauseSession(t, "guard_full", "notifications.team.guard"), "guard-full-role"}
	full.body = full.body.with("client_instance_id", holdingProcess)
	c.register(t, full.causeSession, "the first registration", wantFullPath)
	awaitPulled(t, c.a.consumers, []string{full.id})
	claimFor(t, c, full)
	failed = failNext(full.id)
	c.register(t, full.causeSession, "the full registration after the claim, whose entry write failed", causeWant{path: causeFull, status: http.StatusServiceUnavailable})
	entries.beforeSend = nil
	if !failed.Load() {
		t.Fatalf("the plant did not take: the registration of %s sent no entry write", full.id)
	}

	window := roleClaimLiveWindow(c.a.deps)
	var refusals []string
	for _, s := range []guardSession{unchanged, full} {
		key := store.RoleClaimKeyOf(s.role)
		failure, recorded := c.a.harness.registry.RenewalFailedWithin(key, s.id, window)
		if !recorded || !strings.Contains(failure.Err.Error(), errEntryWritePlanted.Error()) {
			t.Errorf("after the failed entry write of %s the record of %s's renewal is %+v (recorded %t), want the entry write's failure", s.id, s.role, failure, recorded)
		}
		ageRoleClaimBy(t, c.a.harness.client, s.role, 2*window)
		recorder := claimThrough(t, c.a.mux, s.id, s.role, secondProcess)
		answer := requireGuardRefusal(t, recorder, key, s.id, fmt.Sprintf("role %s's renewal for %s failed on this listener", key, s.id))
		if held := storedRoleClaim(t, c.a.harness.registry, key); held.ClientInstanceID != holdingProcess {
			t.Errorf("the stored claim of %s names the process %q after the refused claim, want %q: a claim refused writes nothing", s.role, held.ClientInstanceID, holdingProcess)
		}
		refusals = append(refusals, strings.NewReplacer(s.id, "<session>", key, "<role>").Replace(answer.Error))
	}
	if len(refusals) == 2 && refusals[0] != refusals[1] {
		t.Errorf("the grant guard refused the second process after the unchanged path's failed entry write with\n%s\nand after the full path's with\n%s\nwant the same refusal", refusals[0], refusals[1])
	}
}
