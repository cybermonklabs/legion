package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// requestIDOf is a request ID for the create of the actor name: a UUID made from the name.
func requestIDOf(name string) string {
	h := sha256.Sum256([]byte(name))
	return fmt.Sprintf("%x-%x-%x-%x-%x", h[0:4], h[4:6], h[6:8], h[8:10], h[10:16])
}

func issueActor(key, name string) ActorOwner {
	return ActorOwner{Atespace: "legion-test", Name: name, Project: testProject, Kind: ActorOwnerIssue, Key: key,
		CreateRequestID: requestIDOf(name),
		ActorOwnerState: ActorOwnerState{Template: "legion-actor", IntendedState: ActorRunning,
			TransitionID: "create-" + name, TransitionPhase: "create"}}
}

func controllerActor(name string) ActorOwner {
	owner := issueActor(testProject, name)
	owner.Kind = ActorOwnerController
	return owner
}

// putActorIssues records each key as an issue of project, so that ReserveActorOwner finds it.
func putActorIssues(t *testing.T, st *Store, project string, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if _, err := st.Pool().Exec(t.Context(), `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $1, $2, 'actor owner test', 'implementing', 1, 'in_progress', 'A', 1)`, key, project); err != nil {
			t.Fatalf("record the issue %s of %s: %v", key, project, err)
		}
	}
}

func reserveActor(t *testing.T, st *Store, owner ActorOwner) ActorOwner {
	t.Helper()
	reserved, inserted, err := st.ReserveActorOwner(t.Context(), owner)
	if err != nil || !inserted {
		t.Fatalf("reserve the actor %s: inserted %v, %v; want a new record", owner.Name, inserted, err)
	}
	return reserved
}

func boundActor(t *testing.T, st *Store, owner ActorOwner, uid string) ActorOwner {
	t.Helper()
	reserveActor(t, st, owner)
	bound, err := st.BindActorUID(t.Context(), owner.Project, owner.Atespace, owner.Name, uid)
	if err != nil {
		t.Fatalf("bind the UID %s to %s: %v", uid, owner.Name, err)
	}
	return bound
}

// intendDeleted records that the owner deletes the actor uid of testProject for reason, as ChangeActorOwner does
// before the call to Agent Substrate.
func intendDeleted(t *testing.T, st *Store, uid string, reason ActorDeleteReason) ActorOwner {
	t.Helper()
	read, ok, err := st.ActorOwnerByUID(t.Context(), testProject, uid)
	if err != nil || !ok {
		t.Fatalf("read the record of the actor %s: found %v, %v", uid, ok, err)
	}
	deleting, err := st.ChangeActorOwner(t.Context(), testProject, uid, read.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
		state.IntendedState, state.DeleteReason, state.TransitionID, state.TransitionPhase = ActorDeleted, reason, "delete-"+uid, "delete"
		return state, nil
	})
	if err != nil {
		t.Fatalf("intend the actor %s deleted for %s: %v", uid, reason, err)
	}
	return deleting
}

// deletedActor intends the actor uid of testProject deleted for reason, and then closes its record.
func deletedActor(t *testing.T, st *Store, uid string, reason ActorDeleteReason) ActorOwner {
	t.Helper()
	intendDeleted(t, st, uid, reason)
	marked, err := st.MarkActorDeleted(t.Context(), testProject, uid)
	if err != nil {
		t.Fatalf("mark the actor %s deleted for %s: %v", uid, reason, err)
	}
	return marked
}

func actorNames(owners []ActorOwner) []string {
	names := make([]string, 0, len(owners))
	for _, owner := range owners {
		names = append(names, owner.Name)
	}
	return names
}

type reservation struct {
	owner    ActorOwner
	inserted bool
	err      error
}

func reserveInBackground(ctx context.Context, st *Store, owner ActorOwner) <-chan reservation {
	done := make(chan reservation, 1)
	go func() {
		reserved, inserted, err := st.ReserveActorOwner(ctx, owner)
		done <- reservation{owner: reserved, inserted: inserted, err: err}
	}()
	return done
}

type actorAnswer struct {
	owner ActorOwner
	err   error
}

func inBackground(call func() (ActorOwner, error)) <-chan actorAnswer {
	done := make(chan actorAnswer, 1)
	go func() {
		owner, err := call()
		done <- actorAnswer{owner: owner, err: err}
	}()
	return done
}

// holdWrite runs write in a transaction of its own, and keeps the transaction open, with the row locks that write
// took, until the function it returns lets the transaction commit. That function returns the commit's error.
func holdWrite(t *testing.T, st *Store, what string, write func(ctx context.Context) error) func() error {
	t.Helper()
	written, release, done := make(chan error, 1), make(chan struct{}), make(chan error, 1)
	ctx := t.Context()
	go func() {
		done <- Transact(ctx, st.pool, func(ctx context.Context, _ pgx.Tx) error {
			err := write(ctx)
			written <- err
			if err != nil {
				return err
			}
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	if err := testwait.Receive(t, what, written); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return func() error {
		close(release)
		return testwait.Receive(t, "the commit of "+what, done)
	}
}

// waitsBehindTheHeldWrite fails the test unless the call that answers on done waits for a lock of the held write.
func waitsBehindTheHeldWrite(t *testing.T, st *Store, what string, done <-chan actorAnswer) {
	t.Helper()
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return len(done) > 0 || backendsWaitingOn(t, st, "transactionid") > 0 }) {
		t.Fatalf("%s neither answered nor waited for the held write", what)
	}
	if len(done) > 0 {
		got := <-done
		t.Fatalf("%s answered %+v, %v while the held write was open; want it to wait for the record's lock", what, got.owner, got.err)
	}
}

func backendsWaitingOn(t *testing.T, st *Store, locktype string) int {
	t.Helper()
	var waiting int
	if err := st.Pool().QueryRow(context.Background(), `select count(*) from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid() and `+lockwaittest.WaitingOn(locktype)).Scan(&waiting); err != nil {
		t.Fatalf("read pg_stat_activity and pg_locks: %v", err)
	}
	return waiting
}

func TestReserveActorOwnerRecordsTheActorBeforeItExistsAndKeepsTheOwnersLiveOne(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1", "TEST-2", "TEST-3")
	putActorIssues(t, st, "OTHER", "OTHER-1")
	started := time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC)
	first := issueActor("TEST-1", "test-1-aaaaaaaa")
	first.TransitionStartedAt = &started
	reserved := reserveActor(t, st, first)
	if reserved.UID != "" || reserved.Revision != 1 || reserved.Template != "legion-actor" ||
		reserved.IntendedState != ActorRunning || reserved.TransitionID != "create-test-1-aaaaaaaa" ||
		reserved.TransitionPhase != "create" || reserved.TransitionStartedAt == nil || !reserved.TransitionStartedAt.Equal(started) ||
		reserved.DeleteReason != "" || reserved.DeletedAt != nil || reserved.CreatedAt.IsZero() {
		t.Fatalf("the reservation wrote %+v, want the actor as given at revision 1 with no UID", reserved)
	}

	again, inserted, err := st.ReserveActorOwner(ctx, issueActor("TEST-1", "test-1-bbbbbbbb"))
	if err != nil || inserted || again.Name != first.Name {
		t.Fatalf("a second reservation for TEST-1 = %q, inserted %v, %v; want the first actor %q and nothing written", again.Name, inserted, err, first.Name)
	}
	if _, inserted, err := st.ReserveActorOwner(ctx, issueActor("TEST-2", first.Name)); !errors.Is(err, ErrActorNameTaken) || inserted {
		t.Fatalf("a reservation of the first actor's name for TEST-2 = inserted %v, %v; want ErrActorNameTaken", inserted, err)
	}
	second := reserveActor(t, st, issueActor("TEST-2", "test-2-aaaaaaaa"))
	// The owner's live record comes before the name: TEST-1 asks for the name of TEST-2's actor, and gets its own.
	if got, inserted, err := st.ReserveActorOwner(ctx, issueActor("TEST-1", second.Name)); err != nil || inserted || got.Name != first.Name {
		t.Fatalf("a reservation for TEST-1 of the name of TEST-2's actor = %q, inserted %v, %v; want TEST-1's live actor %q and nothing written",
			got.Name, inserted, err, first.Name)
	}
	controller := reserveActor(t, st, controllerActor("controller-aaaaaaaa"))

	withUID := issueActor("TEST-3", "test-3-aaaaaaaa")
	withUID.UID = "uid-3"
	deleted := issueActor("TEST-3", "test-3-aaaaaaaa")
	deleted.IntendedState = ActorDeleted
	withReason := issueActor("TEST-3", "test-3-aaaaaaaa")
	withReason.DeleteReason = ActorDeleteCleanup
	otherController := controllerActor("controller-bbbbbbbb")
	otherController.Key = "OTHER"
	otherIssue := issueActor("OTHER-1", "other-1-aaaaaaaa")
	noIssue := issueActor("TEST-9", "test-9-aaaaaaaa")
	noRequestID := issueActor("TEST-3", "test-3-aaaaaaaa")
	noRequestID.CreateRequestID = ""
	badRequestID := issueActor("TEST-3", "test-3-aaaaaaaa")
	badRequestID.CreateRequestID = "not-a-uuid"
	withActivation := issueActor("TEST-3", "test-3-aaaaaaaa")
	withActivation.ActivationUID = "activation-3"
	withVolume := issueActor("TEST-3", "test-3-aaaaaaaa")
	withVolume.Volumes = []string{"volume-3"}
	withPool := issueActor("TEST-3", "test-3-aaaaaaaa")
	withPool.WorkerPool = "mvm-8g-a"
	for _, refused := range []struct {
		what   string
		owner  ActorOwner
		is     error
		reason string
	}{
		{"a reservation that holds a UID", withUID, nil, "so it holds no UID"},
		{"a reservation intended deleted", deleted, nil, "so it is not intended deleted"},
		{"a reservation with a delete reason", withReason, ErrActorReasonNotDeleted, ""},
		{"a controller's actor whose key is another project", otherController, ErrActorControllerKey, ""},
		{"an actor of an issue of another project", otherIssue, ErrActorIssueNotInProject, "names no issue of the project"},
		{"an actor of a key that no issue has", noIssue, ErrActorIssueNotInProject, "names no issue of the project"},
		{"a reservation with no atespace", ActorOwner{Name: "test-3-aaaaaaaa", Project: testProject, Kind: ActorOwnerIssue, Key: "TEST-3"},
			nil, "needs the actor's atespace and name"},
		{"a reservation with no owner's key", ActorOwner{Atespace: "legion-test", Name: "test-3-aaaaaaaa", Project: testProject, Kind: ActorOwnerIssue},
			nil, "needs the project and the key"},
		{"a reservation of another kind", ActorOwner{Atespace: "legion-test", Name: "test-3-aaaaaaaa", Project: testProject, Kind: "task", Key: "TEST-3",
			CreateRequestID: requestIDOf("test-3-aaaaaaaa"),
			ActorOwnerState: ActorOwnerState{Template: "legion-actor", IntendedState: ActorRunning}}, nil, "actor_owners_owner_kind_check"},
		{"a reservation with no intent stated", ActorOwner{Atespace: "legion-test", Name: "test-3-aaaaaaaa", Project: testProject, Kind: ActorOwnerIssue,
			Key: "TEST-3", CreateRequestID: requestIDOf("test-3-aaaaaaaa"), ActorOwnerState: ActorOwnerState{Template: "legion-actor"}}, nil, "actor_owners_intended_state_check"},
		{"a reservation with no request ID", noRequestID, nil, "needs the request ID that the actor's CreateActor sends"},
		{"a reservation with a request ID that is no UUID", badRequestID, nil, "invalid input syntax for type uuid"},
		{"a reservation with an activation", withActivation, nil, "so it holds no activation, no volume and no worker pool"},
		{"a reservation with a volume", withVolume, nil, "so it holds no activation, no volume and no worker pool"},
		{"a reservation with a worker pool", withPool, nil, "so it holds no activation, no volume and no worker pool"},
	} {
		_, inserted, err := st.ReserveActorOwner(ctx, refused.owner)
		if err == nil || inserted || refused.is != nil && !errors.Is(err, refused.is) || !strings.Contains(err.Error(), refused.reason) {
			t.Errorf("%s = inserted %v, %v; want a refusal (%v) that says %q", refused.what, inserted, err, refused.is, refused.reason)
		}
	}
	// An issue of another project gets the refusal of a key that no issue has, in the same words: it names neither the
	// other project nor anything of its issue but the key that the caller gave.
	_, _, foreign := st.ReserveActorOwner(ctx, issueActor("OTHER-1", "test-4-aaaaaaaa"))
	_, _, absent := st.ReserveActorOwner(ctx, issueActor("TEST-9", "test-4-aaaaaaaa"))
	if !errors.Is(foreign, ErrActorIssueNotInProject) || absent == nil || strings.ReplaceAll(foreign.Error(), "OTHER-1", "TEST-9") != absent.Error() ||
		strings.Contains(strings.ReplaceAll(foreign.Error(), "OTHER-1", ""), "OTHER") {
		t.Errorf("the refusal of the issue OTHER-1 of OTHER = %v; want ErrActorIssueNotInProject, in the words of the refusal of a key that no issue has (%v), and no other mention of OTHER",
			foreign, absent)
	}
	want := []string{controller.Name, first.Name, second.Name}
	if owners, err := st.ActorOwners(ctx, testProject); err != nil || !slices.Equal(actorNames(owners), want) {
		t.Fatalf("the records after the reservations are %q, %v; want %q", actorNames(owners), err, want)
	}
}

// The reservation's insert meets the owner's live record and writes nothing. The record is then closed before the
// reservation reads it, so the name is free and the owner has no live record: the reservation inserts again. An
// after-statement trigger holds the reservation between its insert and its read.
func TestAReservationWhoseConflictIsGoneWhenItReadsInsertsItsOwnRecord(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1")
	first := reserveActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"))
	execAll(t, st, `create function hold_after_actor_owner_insert() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_lock_shared(7316031637);
			perform pg_advisory_unlock_shared(7316031637);
			return null;
		end $$`,
		`create trigger hold_after_actor_owner_insert after insert on actor_owners
			for each statement execute function hold_after_actor_owner_insert()`)
	conn, release, err := st.PG().AcquireUngated(ctx)
	if err != nil {
		t.Fatalf("acquire a connection that holds the reservation: %v", err)
	}
	defer release()
	defer conn.Release()
	defer func() { _, _ = conn.Exec(context.Background(), `select pg_advisory_unlock_all()`) }()
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(7316031637)`); err != nil {
		t.Fatalf("take the key that holds the reservation: %v", err)
	}

	done := reserveInBackground(ctx, st, issueActor("TEST-1", "test-1-bbbbbbbb"))
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return len(done) > 0 || backendsWaitingOn(t, st, "advisory") > 0 }) {
		t.Fatal("the reservation neither answered nor stopped after its insert")
	}
	if len(done) > 0 {
		got := <-done
		t.Fatalf("the reservation answered %q, inserted %v, %v before the trigger let it read; want it held after its insert", got.owner.Name, got.inserted, got.err)
	}
	if _, err := conn.Exec(ctx, `update actor_owners set intended_state = 'deleted', delete_reason = 'unbound', deleted_at = clock_timestamp()
		where actor_name = $1`, first.Name); err != nil {
		t.Fatalf("close the first actor's record: %v", err)
	}
	if _, err := conn.Exec(ctx, `select pg_advisory_unlock(7316031637)`); err != nil {
		t.Fatalf("let the reservation go on: %v", err)
	}
	got := testwait.Receive(t, "the reservation", done)
	if got.err != nil || !got.inserted || got.owner.Name != "test-1-bbbbbbbb" {
		t.Fatalf("the reservation whose conflict was closed before it read it = %q, inserted %v, %v; want its own record inserted",
			got.owner.Name, got.inserted, got.err)
	}
}

// reservationInterleave runs writes of the test, each on a connection of its own, between the statements of one
// reservation: as each statement of the reservation that names actor_owners ends, it runs the next write. It sees
// only the statements of a context that carries interleavedReservation.
type reservationInterleave struct {
	config *pgx.ConnConfig
	writes []string
	ran    int
	err    error
}

type interleavedReservation struct{}

type actorOwnersStatement struct{}

func (r *reservationInterleave) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(interleavedReservation{}) != nil && strings.Contains(data.SQL, "actor_owners") {
		return context.WithValue(ctx, actorOwnersStatement{}, true)
	}
	return ctx
}

func (r *reservationInterleave) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(actorOwnersStatement{}) == nil || r.err != nil || r.ran == len(r.writes) {
		return
	}
	write := r.writes[r.ran]
	r.ran++
	other, err := pgx.ConnectConfig(context.Background(), r.config.Copy())
	if err != nil {
		r.err = err
		return
	}
	defer func() { _ = other.Close(context.Background()) }()
	_, r.err = other.Exec(context.Background(), write)
}

// Three reservations of one owner: the insert of this one meets the owner's live record, that record is closed, and
// another reservation of the owner takes this one's name between this one's two reads. The name is the owner's own:
// the reservation answers the owner's live record, which holds it, not ErrActorNameTaken. A tracer runs the close as
// the reservation's insert ends, and the other reservation's insert as its first read ends.
func TestAReservationWhoseNameTheOwnersNextRecordTookAnswersThatRecord(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	putActorIssues(t, st, testProject, "TEST-1")
	first := reserveActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"))
	trace := &reservationInterleave{config: st.pool.Config().ConnConfig.Copy(), writes: []string{
		`update actor_owners set intended_state = 'deleted', delete_reason = 'unbound', deleted_at = clock_timestamp()
			where actor_name = '` + first.Name + `'`,
		`insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state, create_request_id)
			values ('legion-test', 'test-1-bbbbbbbb', '` + testProject + `', 'issue', 'TEST-1', 'legion-actor', 'running', '` + requestIDOf("test-1-bbbbbbbb") + `')`,
	}}
	// A pool whose gate names a project sends no write until it takes the leader epoch, so the traced store is opened
	// as migratedStore opens its own: with no gate, and with the project in use.
	traced, err := OpenGated(t.Context(), st.pool.Config().ConnString(), pg.Gate{}, trace)
	if err != nil {
		t.Fatalf("open the traced store: %v", err)
	}
	traced.Pool().UseProject(testProject)
	t.Cleanup(traced.Close)
	got, inserted, err := traced.ReserveActorOwner(context.WithValue(t.Context(), interleavedReservation{}, true), issueActor("TEST-1", "test-1-bbbbbbbb"))
	if trace.err != nil || trace.ran != len(trace.writes) {
		t.Fatalf("the tracer ran %d of the %d writes between the reservation's statements, %v; want each. The reservation answered %q, inserted %v, %v",
			trace.ran, len(trace.writes), trace.err, got.Name, inserted, err)
	}
	if err != nil || inserted || got.Name != "test-1-bbbbbbbb" || got.DeletedAt != nil {
		t.Fatalf("the reservation whose name the owner's next record took = %q, inserted %v, %v; want that live record and nothing written",
			got.Name, inserted, err)
	}
}

func TestConcurrentReservationsOfOneOwnerKeepOneLiveRecord(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"commit", "rollback"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := t.Context()
			putActorIssues(t, st, testProject, "TEST-1")
			conn, release, err := st.PG().AcquireUngated(ctx)
			if err != nil {
				t.Fatalf("acquire a connection for the other reservation: %v", err)
			}
			defer release()
			defer conn.Release()
			other, err := conn.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the other reservation: %v", err)
			}
			defer func() { _ = other.Rollback(context.Background()) }()
			if _, err := other.Exec(ctx, `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state,
					create_request_id)
				values ('legion-test', 'test-1-aaaaaaaa', $1, 'issue', 'TEST-1', 'legion-actor', 'running', $2)`, testProject, requestIDOf("test-1-aaaaaaaa")); err != nil {
				t.Fatalf("insert the other reservation's live record: %v", err)
			}

			done := reserveInBackground(ctx, st, issueActor("TEST-1", "test-1-bbbbbbbb"))
			if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return len(done) > 0 || backendsWaitingOn(t, st, "transactionid") > 0 }) {
				t.Fatal("the reservation neither answered nor waited for the other reservation's transaction")
			}
			if len(done) > 0 {
				got := <-done
				t.Fatalf("the reservation answered %q, inserted %v, %v while the other live record was uncommitted; want it to wait", got.owner.Name, got.inserted, got.err)
			}
			want, inserted := "test-1-aaaaaaaa", false
			if end == "commit" {
				err = other.Commit(ctx)
			} else {
				err = other.Rollback(ctx)
				want, inserted = "test-1-bbbbbbbb", true
			}
			if err != nil {
				t.Fatalf("%s the other reservation: %v", end, err)
			}
			got := testwait.Receive(t, "the reservation", done)
			if got.err != nil || got.inserted != inserted || got.owner.Name != want {
				t.Fatalf("the reservation after the other's %s = %q, inserted %v, %v; want %q, inserted %v", end, got.owner.Name, got.inserted, got.err, want, inserted)
			}
			if live, ok, err := st.LiveActorOwner(ctx, testProject, ActorOwnerIssue, "TEST-1"); err != nil || !ok || live.Name != want {
				t.Fatalf("the live actor of TEST-1 = %q, found %v, %v; want %q alone", live.Name, ok, err, want)
			}
		})
	}
}

func TestBindActorUIDWritesTheUIDOnceAndRefusesAnother(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1", "TEST-2")
	owner := issueActor("TEST-1", "test-1-aaaaaaaa")
	bound := boundActor(t, st, owner, "uid-1")
	if bound.UID != "uid-1" || bound.Revision != 2 {
		t.Fatalf("the bound record holds the UID %q at revision %d, want uid-1 at 2", bound.UID, bound.Revision)
	}
	if again, err := st.BindActorUID(ctx, testProject, owner.Atespace, owner.Name, "uid-1"); err != nil || again.UID != "uid-1" || again.Revision != 2 {
		t.Fatalf("the same UID again = %q at revision %d, %v; want no change", again.UID, again.Revision, err)
	}
	if _, err := st.BindActorUID(ctx, testProject, owner.Atespace, owner.Name, "uid-2"); !errors.Is(err, ErrActorUIDBound) {
		t.Fatalf("another UID = %v, want ErrActorUIDBound", err)
	}
	if read, ok, err := st.ActorOwnerByUID(ctx, testProject, "uid-1"); err != nil || !ok || read.Name != owner.Name || read.Revision != 2 {
		t.Fatalf("the record after the refused UID = %q at revision %d, found %v, %v; want %s unchanged", read.Name, read.Revision, ok, err, owner.Name)
	}
	if _, ok, err := st.ActorOwnerByUID(ctx, testProject, "uid-2"); err != nil || ok {
		t.Fatalf("a read by the refused UID found %v, %v; want nothing", ok, err)
	}
	second := reserveActor(t, st, issueActor("TEST-2", "test-2-aaaaaaaa"))
	if _, err := st.BindActorUID(ctx, testProject, second.Atespace, second.Name, "uid-1"); !errors.Is(err, ErrActorUIDTaken) {
		t.Fatalf("the UID of the first actor bound to the second = %v, want ErrActorUIDTaken", err)
	}
	if _, err := st.BindActorUID(ctx, testProject, owner.Atespace, "test-9-aaaaaaaa", "uid-9"); !errors.Is(err, ErrNoActorOwner) {
		t.Fatalf("a UID for an actor with no record = %v, want ErrNoActorOwner", err)
	}
	// The record with no UID holds the empty UID as it reads: only the guard tells an empty UID from the same UID again.
	if got, err := st.BindActorUID(ctx, testProject, second.Atespace, second.Name, ""); err == nil || !strings.Contains(err.Error(), "the UID is empty") {
		t.Fatalf("an empty UID for the record with no UID = %+v, %v; want it refused as empty", got, err)
	}
	if live, ok, err := st.LiveActorOwner(ctx, testProject, ActorOwnerIssue, "TEST-2"); err != nil || !ok || live.UID != "" || live.Revision != second.Revision {
		t.Fatalf("the record with no UID after the refused binds = %q at revision %d, found %v, %v; want it unchanged", live.UID, live.Revision, ok, err)
	}
}

func TestActorOwnerByUIDAndLiveActorOwnerReadTheRecord(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1")
	owner := issueActor("TEST-1", "test-1-aaaaaaaa")
	bound := boundActor(t, st, owner, "uid-1")
	if read, ok, err := st.ActorOwnerByUID(ctx, testProject, "uid-1"); err != nil || !ok || read.Name != owner.Name || read.Key != "TEST-1" || read.Kind != ActorOwnerIssue {
		t.Fatalf("the read by UID = %+v, found %v, %v; want %s", read, ok, err, owner.Name)
	}
	if _, ok, err := st.ActorOwnerByUID(ctx, testProject, "uid-0"); err != nil || ok {
		t.Fatalf("a read by an unknown UID found %v, %v; want nothing", ok, err)
	}
	if live, ok, err := st.LiveActorOwner(ctx, testProject, ActorOwnerIssue, "TEST-1"); err != nil || !ok || live.UID != bound.UID {
		t.Fatalf("the live actor of TEST-1 = %q, found %v, %v; want uid-1", live.UID, ok, err)
	}
	for _, other := range []struct {
		project string
		kind    ActorOwnerKind
		key     string
	}{{testProject, ActorOwnerIssue, "TEST-2"}, {testProject, ActorOwnerController, "TEST-1"}, {"OTHER", ActorOwnerIssue, "TEST-1"}} {
		if live, ok, err := st.LiveActorOwner(ctx, other.project, other.kind, other.key); err != nil || ok {
			t.Fatalf("the live actor of the %s %s of %s = %q, found %v, %v; want none", other.kind, other.key, other.project, live.Name, ok, err)
		}
	}
	intendDeleted(t, st, "uid-1", ActorDeleteCleanup)
	if live, ok, err := st.LiveActorOwner(ctx, testProject, ActorOwnerIssue, "TEST-1"); err != nil || !ok || live.UID != "uid-1" || live.IntendedState != ActorDeleted {
		t.Fatalf("the live actor of TEST-1 while its deletion is not confirmed = %q %s, found %v, %v; want uid-1, intended deleted", live.UID, live.IntendedState, ok, err)
	}
	if _, err := st.MarkActorDeleted(ctx, testProject, "uid-1"); err != nil {
		t.Fatalf("mark the actor deleted: %v", err)
	}
	if live, ok, err := st.LiveActorOwner(ctx, testProject, ActorOwnerIssue, "TEST-1"); err != nil || ok {
		t.Fatalf("the live actor of TEST-1 after its deletion = %q, found %v, %v; want none", live.Name, ok, err)
	}
	if read, ok, err := st.ActorOwnerByUID(ctx, testProject, "uid-1"); err != nil || !ok || read.DeletedAt == nil {
		t.Fatalf("the read by UID after the deletion = %+v, found %v, %v; want the closed record", read, ok, err)
	}
}

func TestEveryReadAndWriteOfAnActorKeepsToItsProject(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1", "TEST-2")
	bound := boundActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"), "uid-1")
	unbound := reserveActor(t, st, issueActor("TEST-2", "test-2-aaaaaaaa"))
	const other = "OTHER"
	if read, ok, err := st.ActorOwnerByUID(ctx, other, "uid-1"); err != nil || ok {
		t.Errorf("a read of uid-1 for %s found %q, %v, %v; want nothing: the record is %s's", other, read.Name, ok, err, testProject)
	}
	for _, write := range []struct {
		what string
		call func() error
	}{
		{"a change", func() error {
			_, err := st.ChangeActorOwner(ctx, other, "uid-1", bound.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
				state.TransitionPhase = "policy"
				return state, nil
			})
			return err
		}},
		{"a deletion", func() error { _, err := st.MarkActorDeleted(ctx, other, "uid-1"); return err }},
		{"a UID", func() error {
			_, err := st.BindActorUID(ctx, other, unbound.Atespace, unbound.Name, "uid-2")
			return err
		}},
		{"a close of the record with no UID", func() error {
			_, err := st.CloseUnboundActorOwner(ctx, other, unbound.Atespace, unbound.Name)
			return err
		}},
	} {
		if err := write.call(); !errors.Is(err, ErrNoActorOwner) {
			t.Errorf("%s for %s of a record of %s = %v, want ErrNoActorOwner", write.what, other, testProject, err)
		}
	}
	if read, _, err := st.ActorOwnerByUID(ctx, testProject, "uid-1"); err != nil || read.Revision != bound.Revision || read.DeletedAt != nil {
		t.Errorf("the bound record after the other project's writes = revision %d, deleted at %v, %v; want it unchanged", read.Revision, read.DeletedAt, err)
	}
	if read, ok, err := st.LiveActorOwner(ctx, testProject, ActorOwnerIssue, "TEST-2"); err != nil || !ok || read.UID != "" || read.Revision != unbound.Revision {
		t.Errorf("the record with no UID after the other project's writes = %+v, found %v, %v; want it unchanged", read, ok, err)
	}
}

func TestActorOwnersReadsEveryActorOfTheProjectThatMayStillExist(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1", "TEST-2", "TEST-3")
	putActorIssues(t, st, "OTHER", "OTHER-1")
	boundActor(t, st, issueActor("TEST-2", "test-2-aaaaaaaa"), "uid-2")
	boundActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"), "uid-1")
	intendDeleted(t, st, "uid-1", ActorDeleteCleanup)
	replacement := issueActor("TEST-1", "test-1-bbbbbbbb")
	if _, inserted, err := st.ReserveActorOwner(ctx, replacement); !errors.Is(err, ErrActorOwnerDeleting) || inserted {
		t.Fatalf("a new actor of TEST-1 while its first is intended deleted and not recorded gone = inserted %v, %v; want ErrActorOwnerDeleting", inserted, err)
	}
	boundActor(t, st, issueActor("TEST-3", "test-3-aaaaaaaa"), "uid-3")
	deletedActor(t, st, "uid-3", ActorDeleteRescued)
	boundActor(t, st, controllerActor("controller-aaaaaaaa"), "uid-c")
	other := issueActor("OTHER-1", "other-1-aaaaaaaa")
	other.Project, other.Atespace = "OTHER", "legion-other"
	boundActor(t, st, other, "uid-o")

	owners, err := st.ActorOwners(ctx, testProject)
	want := []string{"controller-aaaaaaaa", "test-1-aaaaaaaa", "test-2-aaaaaaaa"}
	if err != nil || !slices.Equal(actorNames(owners), want) {
		t.Fatalf("the actors of %s = %q, %v; want %q: every record but the closed one of TEST-3 and the other project's", testProject, actorNames(owners), err, want)
	}
	if owners[1].IntendedState != ActorDeleted || owners[1].DeletedAt != nil {
		t.Fatalf("the actor whose deletion is not confirmed reads %s, deleted at %v; want intended deleted and no deletion time", owners[1].IntendedState, owners[1].DeletedAt)
	}
	if _, err := st.MarkActorDeleted(ctx, testProject, "uid-1"); err != nil {
		t.Fatalf("confirm the deletion of TEST-1's first actor: %v", err)
	}
	boundActor(t, st, replacement, "uid-1b")
	owners, err = st.ActorOwners(ctx, testProject)
	want = []string{"controller-aaaaaaaa", "test-1-bbbbbbbb", "test-2-aaaaaaaa"}
	if err != nil || !slices.Equal(actorNames(owners), want) {
		t.Fatalf("the actors of %s after TEST-1's first actor is recorded gone = %q, %v; want %q", testProject, actorNames(owners), err, want)
	}
	if none, err := st.ActorOwners(ctx, "NONE"); err != nil || len(none) != 0 {
		t.Fatalf("the actors of a project with none = %q, %v; want none", actorNames(none), err)
	}
}

// TreeActorOwners reads the live issue actors of one tree of one project: not another tree's, not another project's
// tree of the same name, not the controller's, and not a closed record. A record intended deleted is read, since its
// actor may still exist.
func TestTreeActorOwnersReadsTheLiveIssueActorsOfOneTree(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	for _, issue := range []struct{ key, tree, project string }{
		{"TEST-1", "TEST-1", testProject}, {"TEST-2", "TEST-1", testProject}, {"TEST-3", "TEST-1", testProject},
		{"TEST-4", "TEST-4", testProject}, {"OTHER-1", "TEST-1", "OTHER"},
	} {
		if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $2, $3, 'actor owner test', 'implementing', 1, 'in_progress', 'A', 1)`, issue.key, issue.tree, issue.project); err != nil {
			t.Fatalf("record the issue %s: %v", issue.key, err)
		}
	}
	boundActor(t, st, issueActor("TEST-2", "test-2-aaaaaaaa"), "uid-2")
	boundActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"), "uid-1")
	intendDeleted(t, st, "uid-1", ActorDeleteCleanup)
	boundActor(t, st, issueActor("TEST-3", "test-3-aaaaaaaa"), "uid-3")
	deletedActor(t, st, "uid-3", ActorDeleteRescued)
	boundActor(t, st, issueActor("TEST-4", "test-4-aaaaaaaa"), "uid-4")
	boundActor(t, st, controllerActor("controller-aaaaaaaa"), "uid-c")
	other := issueActor("OTHER-1", "other-1-aaaaaaaa")
	other.Project, other.Atespace = "OTHER", "legion-other"
	boundActor(t, st, other, "uid-o")

	owners, err := st.TreeActorOwners(ctx, testProject, "TEST-1")
	want := []string{"test-1-aaaaaaaa", "test-2-aaaaaaaa"}
	if err != nil || !slices.Equal(actorNames(owners), want) {
		t.Fatalf("the issue actors of tree TEST-1 of %s = %q, %v; want %q", testProject, actorNames(owners), err, want)
	}
	if owners[0].IntendedState != ActorDeleted || owners[0].DeleteReason != ActorDeleteCleanup {
		t.Fatalf("TEST-1's actor reads %s for %q, want intended deleted for cleanup", owners[0].IntendedState, owners[0].DeleteReason)
	}
	if owners, err := st.TreeActorOwners(ctx, testProject, "TEST-4"); err != nil || !slices.Equal(actorNames(owners), []string{"test-4-aaaaaaaa"}) {
		t.Fatalf("the issue actors of tree TEST-4 = %q, %v; want test-4-aaaaaaaa", actorNames(owners), err)
	}
	if owners, err := st.TreeActorOwners(ctx, testProject, "TEST-9"); err != nil || len(owners) != 0 {
		t.Fatalf("the issue actors of a tree with none = %q, %v; want none", actorNames(owners), err)
	}
}

func TestChangeActorOwnerWritesOnlyOverTheRevisionItRead(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1")
	bound := boundActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"), "uid-1")
	timer := time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)
	changed, err := st.ChangeActorOwner(ctx, testProject, "uid-1", bound.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
		state.IntendedState, state.TransitionID, state.TransitionPhase, state.TransitionStartedAt = ActorSuspended, "suspend-1", "suspend", nil
		state.EarliestTimerAt, state.SuspendedSince, state.SuspendedSeconds = &timer, &timer, 7
		state.Template = "legion-actor-2"
		return state, nil
	})
	if err != nil {
		t.Fatalf("change the record at its revision: %v", err)
	}
	if changed.Revision != bound.Revision+1 || changed.IntendedState != ActorSuspended || changed.TransitionID != "suspend-1" ||
		changed.TransitionPhase != "suspend" || changed.TransitionStartedAt != nil || changed.EarliestTimerAt == nil ||
		!changed.EarliestTimerAt.Equal(timer) || changed.SuspendedSince == nil || !changed.SuspendedSince.Equal(timer) ||
		changed.SuspendedSeconds != 7 || changed.Template != "legion-actor-2" {
		t.Fatalf("the change wrote %+v, want the changed fields at revision %d", changed, bound.Revision+1)
	}
	if changed.Atespace != bound.Atespace || changed.Name != bound.Name || changed.UID != "uid-1" || changed.Project != testProject ||
		changed.Kind != ActorOwnerIssue || changed.Key != "TEST-1" || changed.DeletedAt != nil || !changed.CreatedAt.Equal(bound.CreatedAt) {
		t.Fatalf("the change wrote %+v, want the actor, its owner, its deletion time and its creation as they were", changed)
	}

	if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", bound.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
		state.IntendedState = ActorRunning
		return state, nil
	}); !errors.Is(err, ErrActorOwnerChanged) {
		t.Fatalf("a change over the stale revision %d = %v, want ErrActorOwnerChanged", bound.Revision, err)
	}
	refusal := errors.New("the transition is not due")
	if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", changed.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
		state.IntendedState = ActorRunning
		return state, refusal
	}); !errors.Is(err, refusal) {
		t.Fatalf("a change that returns an error = %v, want that error", err)
	}
	for _, refused := range []struct {
		what   string
		state  ActorIntendedState
		reason ActorDeleteReason
		want   error
	}{
		{"a deletion with no reason", ActorDeleted, "", ErrActorDeleteNoReason},
		{"a delete reason on a suspended record", ActorSuspended, ActorDeleteCleanup, ErrActorReasonNotDeleted},
		{"a delete reason on a running record", ActorRunning, ActorDeleteRescued, ErrActorReasonNotDeleted},
		{"a deletion for the unknown reason lost", ActorDeleted, "lost", ErrUnknownActorDeleteReason},
		{"a deletion for the reason unbound, which a close alone writes", ActorDeleted, ActorDeleteUnbound, ErrUnknownActorDeleteReason},
	} {
		if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", changed.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
			state.IntendedState, state.DeleteReason = refused.state, refused.reason
			return state, nil
		}); !errors.Is(err, refused.want) {
			t.Errorf("%s = %v, want %v", refused.what, err, refused.want)
		}
	}
	if read, _, err := st.ActorOwnerByUID(ctx, testProject, "uid-1"); err != nil || read.Revision != changed.Revision || read.IntendedState != ActorSuspended || read.DeleteReason != "" {
		t.Fatalf("the record after the refused changes = revision %d, %s for %q, %v; want revision %d, suspended, no reason",
			read.Revision, read.IntendedState, read.DeleteReason, err, changed.Revision)
	}
	if _, err := st.ChangeActorOwner(ctx, testProject, "uid-0", 1, func(state ActorOwnerState) (ActorOwnerState, error) { return state, nil }); !errors.Is(err, ErrNoActorOwner) {
		t.Fatalf("a change of an actor with no record = %v, want ErrNoActorOwner", err)
	}
}

// The reservation keeps the create's request ID, in lowercase, and no later write changes it. A change writes what a
// lifecycle response said of the actor, its activation and its volumes, and a change that keeps them leaves them; the
// close of the record ends its activation and keeps its volumes. Control: a ChangeActorOwner that writes neither
// column leaves the record with no activation and no volume after the first change.
func TestAnActorOwnerRecordKeepsItsRequestIDAndWhatALifecycleResponseSaid(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1")
	owner := issueActor("TEST-1", "test-1-aaaaaaaa")
	owner.CreateRequestID = strings.ToUpper(owner.CreateRequestID)
	reserved := reserveActor(t, st, owner)
	if want := strings.ToLower(owner.CreateRequestID); reserved.CreateRequestID != want || reserved.ActivationUID != "" || len(reserved.Volumes) != 0 {
		t.Fatalf("the reservation holds request ID %q, activation %q and volumes %q; want %q, none and none",
			reserved.CreateRequestID, reserved.ActivationUID, reserved.Volumes, want)
	}
	bound, err := st.BindActorUID(ctx, testProject, owner.Atespace, owner.Name, "uid-1")
	if err != nil || bound.CreateRequestID != reserved.CreateRequestID {
		t.Fatalf("the bound record holds request ID %q, %v; want the reservation's %q", bound.CreateRequestID, err, reserved.CreateRequestID)
	}
	resumed, err := st.ChangeActorOwner(ctx, testProject, "uid-1", bound.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
		state.ActivationUID, state.Volumes = "activation-1", []string{"volume-1"}
		return state, nil
	})
	if err != nil || resumed.ActivationUID != "activation-1" || !slices.Equal(resumed.Volumes, []string{"volume-1"}) {
		t.Fatalf("the change wrote activation %q and volumes %q, %v; want activation-1 and [volume-1]", resumed.ActivationUID, resumed.Volumes, err)
	}
	kept, err := st.ChangeActorOwner(ctx, testProject, "uid-1", resumed.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
		state.TransitionID, state.TransitionPhase = "suspend-1", "suspending"
		return state, nil
	})
	if err != nil || kept.ActivationUID != "activation-1" || !slices.Equal(kept.Volumes, []string{"volume-1"}) || kept.CreateRequestID != reserved.CreateRequestID {
		t.Fatalf("a change of the transition left activation %q, volumes %q and request ID %q, %v; want them as they were",
			kept.ActivationUID, kept.Volumes, kept.CreateRequestID, err)
	}
	deleting := intendDeleted(t, st, "uid-1", ActorDeleteCleanup)
	closed, err := st.MarkActorDeleted(ctx, testProject, "uid-1")
	if err != nil || closed.ActivationUID != "" || !slices.Equal(closed.Volumes, deleting.Volumes) {
		t.Fatalf("the closed record holds activation %q and volumes %q, %v; want no activation and the volumes %q", closed.ActivationUID, closed.Volumes, err, deleting.Volumes)
	}
}

func TestChangeActorOwnerKeepsARecordIntendedDeletedDeleted(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1")
	boundActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"), "uid-1")
	deleting := intendDeleted(t, st, "uid-1", ActorDeleteCleanup)
	for _, state := range []ActorIntendedState{ActorRunning, ActorSuspended} {
		if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", deleting.Revision, func(next ActorOwnerState) (ActorOwnerState, error) {
			next.IntendedState = state
			return next, nil
		}); !errors.Is(err, ErrActorRevived) {
			t.Fatalf("a change of the record intended deleted to %s = %v, want ErrActorRevived", state, err)
		}
	}
	for _, reason := range []ActorDeleteReason{ActorDeleteRescued, ""} {
		if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", deleting.Revision, func(next ActorOwnerState) (ActorOwnerState, error) {
			next.DeleteReason = reason
			return next, nil
		}); !errors.Is(err, ErrActorDeleteReason) {
			t.Fatalf("a change of the delete reason of the record intended deleted for cleanup to %q = %v, want ErrActorDeleteReason", reason, err)
		}
	}
	kept, err := st.ChangeActorOwner(ctx, testProject, "uid-1", deleting.Revision, func(next ActorOwnerState) (ActorOwnerState, error) {
		next.TransitionPhase = "delete-wait"
		return next, nil
	})
	if err != nil || kept.IntendedState != ActorDeleted || kept.DeleteReason != ActorDeleteCleanup || kept.TransitionPhase != "delete-wait" {
		t.Fatalf("a change that keeps the record intended deleted = %s for %q, %q, %v; want it written, still for cleanup",
			kept.IntendedState, kept.DeleteReason, kept.TransitionPhase, err)
	}
	if live, ok, err := st.LiveActorOwner(ctx, testProject, ActorOwnerIssue, "TEST-1"); err != nil || !ok || live.Name != deleting.Name || live.IntendedState != ActorDeleted {
		t.Fatalf("the live actor of TEST-1 = %q %s, found %v, %v; want %s, still intended deleted", live.Name, live.IntendedState, ok, err, deleting.Name)
	}
}

func TestMarkActorDeletedClosesTheRecordAndLetsTheOwnerHaveANewActor(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1", "TEST-2")
	bound := boundActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"), "uid-1")
	suspendedSince, timer, started := time.Now().Add(-time.Hour), time.Now().Add(time.Hour), time.Now().Add(-time.Minute)
	suspended, err := st.ChangeActorOwner(ctx, testProject, "uid-1", bound.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
		state.IntendedState, state.SuspendedSince, state.SuspendedSeconds, state.EarliestTimerAt = ActorSuspended, &suspendedSince, 7, &timer
		state.TransitionID, state.TransitionPhase, state.TransitionStartedAt = "suspend-1", "suspend", &started
		return state, nil
	})
	if err != nil {
		t.Fatalf("suspend the actor: %v", err)
	}
	if _, err := st.MarkActorDeleted(ctx, testProject, "uid-1"); !errors.Is(err, ErrActorNotIntendedDeleted) {
		t.Fatalf("a deletion of the suspended actor that no change intended = %v, want ErrActorNotIntendedDeleted", err)
	}
	deleting, err := st.ChangeActorOwner(ctx, testProject, "uid-1", suspended.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
		state.IntendedState, state.DeleteReason, state.TransitionID, state.TransitionPhase = ActorDeleted, ActorDeleteCleanup, "delete-1", "delete"
		return state, nil
	})
	if err != nil {
		t.Fatalf("record the deletion before the call: %v", err)
	}
	if deleting.TransitionStartedAt == nil || deleting.EarliestTimerAt == nil || deleting.SuspendedSince == nil || deleting.SuspendedSeconds != 7 {
		t.Fatalf("the record intended deleted holds the transition start %v, the timer %v, suspended since %v and %d seconds suspended; want each set, for the close to clear",
			deleting.TransitionStartedAt, deleting.EarliestTimerAt, deleting.SuspendedSince, deleting.SuspendedSeconds)
	}
	if _, inserted, err := st.ReserveActorOwner(ctx, issueActor("TEST-1", "test-1-bbbbbbbb")); !errors.Is(err, ErrActorOwnerDeleting) || inserted {
		t.Fatalf("a new actor of TEST-1 before the deletion is confirmed = inserted %v, %v; want ErrActorOwnerDeleting", inserted, err)
	}
	marked, err := st.MarkActorDeleted(ctx, testProject, "uid-1")
	if err != nil {
		t.Fatalf("mark the actor deleted: %v", err)
	}
	if marked.IntendedState != ActorDeleted || marked.DeleteReason != ActorDeleteCleanup || marked.DeletedAt == nil ||
		marked.TransitionID != "" || marked.TransitionPhase != "" || marked.Revision != deleting.Revision+1 || !marked.UpdatedAt.Equal(*marked.DeletedAt) {
		t.Fatalf("the deletion wrote %+v, want intended deleted for cleanup, a deletion time that is the last write, no transition, revision %d", marked, deleting.Revision+1)
	}
	if marked.TransitionStartedAt != nil {
		t.Errorf("the deletion left the transition start %v, want none", marked.TransitionStartedAt)
	}
	if marked.SuspendedSince != nil || marked.EarliestTimerAt != nil {
		t.Errorf("the deletion left suspended since %v and the timer %v, want neither", marked.SuspendedSince, marked.EarliestTimerAt)
	}
	if want := 7 + int64(math.Round(marked.DeletedAt.Sub(*deleting.SuspendedSince).Seconds())); marked.SuspendedSeconds != want {
		t.Errorf("the deletion left %d seconds suspended, want %d: the 7 before, and the time from suspended since to the deletion", marked.SuspendedSeconds, want)
	}
	if again, err := st.MarkActorDeleted(ctx, testProject, "uid-1"); err != nil || again.Revision != marked.Revision ||
		again.DeletedAt == nil || !again.DeletedAt.Equal(*marked.DeletedAt) || again.DeleteReason != ActorDeleteCleanup {
		t.Fatalf("the same deletion again = revision %d for %q, %v; want no change from revision %d", again.Revision, again.DeleteReason, err, marked.Revision)
	}
	if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", marked.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
		state.TransitionPhase = "after"
		return state, nil
	}); !errors.Is(err, ErrActorDeleted) {
		t.Fatalf("a change of the closed record = %v, want ErrActorDeleted", err)
	}
	if _, err := st.MarkActorDeleted(ctx, testProject, "uid-0"); !errors.Is(err, ErrNoActorOwner) {
		t.Fatalf("the deletion of an actor with no record = %v, want ErrNoActorOwner", err)
	}
	next := reserveActor(t, st, issueActor("TEST-1", "test-1-bbbbbbbb"))
	if live, ok, err := st.LiveActorOwner(ctx, testProject, ActorOwnerIssue, "TEST-1"); err != nil || !ok || live.Name != next.Name {
		t.Fatalf("the live actor of TEST-1 after the new reservation = %q, found %v, %v; want %s", live.Name, ok, err, next.Name)
	}

	// A record intended deleted for rescued is closed for rescued: the close keeps the reason that the record holds.
	boundActor(t, st, issueActor("TEST-2", "test-2-aaaaaaaa"), "uid-2")
	intendDeleted(t, st, "uid-2", ActorDeleteRescued)
	if done, err := st.MarkActorDeleted(ctx, testProject, "uid-2"); err != nil || done.DeletedAt == nil || done.TransitionID != "" ||
		done.DeleteReason != ActorDeleteRescued {
		t.Fatalf("the confirmed rescued deletion = %+v, %v; want a deletion time, no transition, and the reason rescued", done, err)
	}
}

// A close that joins a transaction that began seconds earlier records the time of the close: as its deletion time,
// and as the end of the time suspended. now(), the time the transaction began, would record neither.
func TestACloseInsideALongerTransactionCountsTheTimeOfTheClose(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1")
	bound := boundActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"), "uid-1")
	var since time.Time
	if err := st.Pool().QueryRow(ctx, `select clock_timestamp()`).Scan(&since); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	deleting, err := st.ChangeActorOwner(ctx, testProject, "uid-1", bound.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
		state.IntendedState, state.DeleteReason, state.SuspendedSince, state.SuspendedSeconds = ActorDeleted, ActorDeleteCleanup, &since, 7
		return state, nil
	})
	if err != nil {
		t.Fatalf("intend the suspended actor deleted: %v", err)
	}
	const sleep = 3 * time.Second
	var began time.Time
	var marked ActorOwner
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select pg_sleep(3)`); err != nil {
			return err
		}
		var err error
		marked, err = st.MarkActorDeleted(ctx, testProject, "uid-1")
		return err
	}); err != nil {
		t.Fatalf("close the record in a transaction that slept first: %v", err)
	}
	if marked.DeletedAt == nil {
		t.Fatalf("the close wrote %+v, want a deletion time", marked)
	}
	if waited := marked.DeletedAt.Sub(began); waited < sleep {
		t.Errorf("the close recorded its deletion %v after its transaction began, and the transaction slept %v first; want %v at least",
			waited, sleep, sleep)
	}
	if want := 7 + int64(math.Round(marked.DeletedAt.Sub(*deleting.SuspendedSince).Seconds())); marked.SuspendedSeconds != want || want < 7+3 {
		t.Errorf("the close counted %d seconds suspended, want %d, and at least %d: the 7 before, and the time from suspended since to the close",
			marked.SuspendedSeconds, want, 7+3)
	}
	if !marked.UpdatedAt.Equal(*marked.DeletedAt) {
		t.Errorf("the close's last write is at %v and its deletion at %v, want one time", marked.UpdatedAt, marked.DeletedAt)
	}
}

func TestCloseUnboundActorOwnerClosesOnlyARecordThatNeverGotAUID(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1", "TEST-2")
	bound := boundActor(t, st, issueActor("TEST-2", "test-2-aaaaaaaa"), "uid-2")
	if _, err := st.CloseUnboundActorOwner(ctx, testProject, bound.Atespace, bound.Name); !errors.Is(err, ErrActorUIDBound) {
		t.Fatalf("a close of the record that holds the UID uid-2 = %v, want ErrActorUIDBound: its actor may exist", err)
	}
	if read, _, err := st.ActorOwnerByUID(ctx, testProject, "uid-2"); err != nil || read.DeletedAt != nil || read.IntendedState != ActorRunning || read.Revision != bound.Revision {
		t.Fatalf("the bound record after the refused close = %s, deleted at %v, revision %d, %v; want it unchanged", read.IntendedState, read.DeletedAt, read.Revision, err)
	}

	unbound := reserveActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"))
	closed, err := st.CloseUnboundActorOwner(ctx, testProject, unbound.Atespace, unbound.Name)
	if err != nil || closed.UID != "" || closed.IntendedState != ActorDeleted || closed.DeleteReason != ActorDeleteUnbound || closed.DeletedAt == nil ||
		closed.TransitionID != "" || closed.TransitionPhase != "" || closed.Revision != unbound.Revision+1 {
		t.Fatalf("the close of the record with no UID = %+v, %v; want it closed for the reason unbound with no transition at revision %d", closed, err, unbound.Revision+1)
	}
	if live, ok, err := st.LiveActorOwner(ctx, testProject, ActorOwnerIssue, "TEST-1"); err != nil || ok {
		t.Fatalf("the live actor of TEST-1 after the close = %q, found %v, %v; want none", live.Name, ok, err)
	}
	if owners, err := st.ActorOwners(ctx, testProject); err != nil || !slices.Equal(actorNames(owners), []string{bound.Name}) {
		t.Fatalf("the records after the close = %q, %v; want %s alone", actorNames(owners), err, bound.Name)
	}
	if again, err := st.CloseUnboundActorOwner(ctx, testProject, unbound.Atespace, unbound.Name); err != nil || again.Revision != closed.Revision {
		t.Fatalf("the same close again = revision %d, %v; want no change from revision %d", again.Revision, err, closed.Revision)
	}
	if _, err := st.BindActorUID(ctx, testProject, unbound.Atespace, unbound.Name, "uid-1"); !errors.Is(err, ErrActorDeleted) {
		t.Fatalf("a UID bound to the closed record = %v, want ErrActorDeleted", err)
	}
	if _, err := st.CloseUnboundActorOwner(ctx, testProject, unbound.Atespace, "test-9-aaaaaaaa"); !errors.Is(err, ErrNoActorOwner) {
		t.Fatalf("a close of an actor with no record = %v, want ErrNoActorOwner", err)
	}
	reserveActor(t, st, issueActor("TEST-1", "test-1-bbbbbbbb"))
}

// A record that holds the reason cleanup or rescued holds its UID: ChangeActorOwner records either reason only by the
// UID, and the table refuses either reason on a record with no UID. CloseUnboundActorOwner refuses a record that holds
// a UID, so it cannot replace either reason with unbound: not while the record is intended deleted, and not once
// MarkActorDeleted has closed it.
func TestCloseUnboundActorOwnerKeepsTheReasonOfARecordDeletedByItsUID(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1", "TEST-2", "TEST-3")
	for _, actor := range []struct {
		key, name, uid string
		reason         ActorDeleteReason
	}{
		{"TEST-1", "test-1-aaaaaaaa", "uid-1", ActorDeleteCleanup},
		{"TEST-2", "test-2-aaaaaaaa", "uid-2", ActorDeleteRescued},
	} {
		owner := boundActor(t, st, issueActor(actor.key, actor.name), actor.uid)
		refused := func(when string, want ActorOwner) {
			t.Helper()
			if _, err := st.CloseUnboundActorOwner(ctx, testProject, owner.Atespace, owner.Name); !errors.Is(err, ErrActorUIDBound) {
				t.Fatalf("a close as unbound of the record %s for %s = %v, want ErrActorUIDBound", when, actor.reason, err)
			}
			read, _, err := st.ActorOwnerByUID(ctx, testProject, actor.uid)
			if err != nil || read.DeleteReason != actor.reason || read.Revision != want.Revision || (read.DeletedAt == nil) != (want.DeletedAt == nil) {
				t.Fatalf("the record %s after the refused close = %q at revision %d, deleted at %v, %v; want %q at revision %d, unchanged",
					when, read.DeleteReason, read.Revision, read.DeletedAt, err, actor.reason, want.Revision)
			}
		}
		refused("intended deleted", intendDeleted(t, st, actor.uid, actor.reason))
		closed, err := st.MarkActorDeleted(ctx, testProject, actor.uid)
		if err != nil || closed.DeletedAt == nil {
			t.Fatalf("mark the actor %s deleted = deleted at %v, %v; want it closed", actor.uid, closed.DeletedAt, err)
		}
		refused("closed", closed)
	}

	// A record with no UID cannot hold cleanup or rescued, so the only reason that CloseUnboundActorOwner writes over
	// is none.
	unbound := reserveActor(t, st, issueActor("TEST-3", "test-3-aaaaaaaa"))
	for _, reason := range []ActorDeleteReason{ActorDeleteCleanup, ActorDeleteRescued} {
		_, err := st.Pool().Exec(ctx, `update actor_owners set intended_state = 'deleted', delete_reason = $1 where actor_name = $2`, string(reason), unbound.Name)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "actor_owners_bound" {
			t.Fatalf("the reason %s written to the record with no UID = %v, want a check violation (23514) of actor_owners_bound", reason, err)
		}
	}
	if closed, err := st.CloseUnboundActorOwner(ctx, testProject, unbound.Atespace, unbound.Name); err != nil || closed.DeleteReason != ActorDeleteUnbound || closed.DeletedAt == nil {
		t.Fatalf("the close of the record with no UID = %q, deleted at %v, %v; want it closed for the reason unbound", closed.DeleteReason, closed.DeletedAt, err)
	}
}

// Two binds of one UID to one record: the second waits for the first's lock of the record, then finds the UID written
// and answers the record unchanged. Without the lock, it reads the record before the first commits, and writes it again.
func TestTwoBindsOfOneUIDWriteTheRecordOnce(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1")
	owner := reserveActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"))
	commit := holdWrite(t, st, "the first bind", func(ctx context.Context) error {
		_, err := st.BindActorUID(ctx, testProject, owner.Atespace, owner.Name, "uid-1")
		return err
	})
	done := inBackground(func() (ActorOwner, error) {
		return st.BindActorUID(ctx, testProject, owner.Atespace, owner.Name, "uid-1")
	})
	waitsBehindTheHeldWrite(t, st, "the second bind", done)
	if err := commit(); err != nil {
		t.Fatalf("commit the first bind: %v", err)
	}
	got := testwait.Receive(t, "the second bind", done)
	if got.err != nil || got.owner.UID != "uid-1" || got.owner.Revision != 2 {
		t.Fatalf("the second bind of uid-1 = %q at revision %d, %v; want the record as the first bind wrote it, at revision 2",
			got.owner.UID, got.owner.Revision, got.err)
	}
	if read, _, err := st.ActorOwnerByUID(ctx, testProject, "uid-1"); err != nil || read.Revision != 2 {
		t.Fatalf("the record after both binds is at revision %d, %v; want 2: one write", read.Revision, err)
	}
}

// A bind and a close of a record with no UID: the second of the two waits for the first's lock of the record, and then
// refuses for what the first wrote.
func TestABindAndACloseOfARecordWithNoUIDEachSeeWhatTheOtherWrote(t *testing.T) {
	t.Parallel()
	t.Run("the close first", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		ctx := t.Context()
		putActorIssues(t, st, testProject, "TEST-1")
		owner := reserveActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"))
		commit := holdWrite(t, st, "the close", func(ctx context.Context) error {
			_, err := st.CloseUnboundActorOwner(ctx, testProject, owner.Atespace, owner.Name)
			return err
		})
		done := inBackground(func() (ActorOwner, error) {
			return st.BindActorUID(ctx, testProject, owner.Atespace, owner.Name, "uid-1")
		})
		waitsBehindTheHeldWrite(t, st, "the bind", done)
		if err := commit(); err != nil {
			t.Fatalf("commit the close: %v", err)
		}
		if got := testwait.Receive(t, "the bind", done); !errors.Is(got.err, ErrActorDeleted) {
			t.Fatalf("the bind after the close = %q at revision %d, %v; want ErrActorDeleted", got.owner.UID, got.owner.Revision, got.err)
		}
		if read, ok, err := st.ActorOwnerByUID(ctx, testProject, "uid-1"); err != nil || ok {
			t.Fatalf("the read by uid-1 after the close and the bind = %+v, found %v, %v; want nothing: the closed record holds no UID", read, ok, err)
		}
	})
	t.Run("the bind first", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		ctx := t.Context()
		putActorIssues(t, st, testProject, "TEST-1")
		owner := reserveActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"))
		commit := holdWrite(t, st, "the bind", func(ctx context.Context) error {
			_, err := st.BindActorUID(ctx, testProject, owner.Atespace, owner.Name, "uid-1")
			return err
		})
		done := inBackground(func() (ActorOwner, error) {
			return st.CloseUnboundActorOwner(ctx, testProject, owner.Atespace, owner.Name)
		})
		waitsBehindTheHeldWrite(t, st, "the close", done)
		if err := commit(); err != nil {
			t.Fatalf("commit the bind: %v", err)
		}
		if got := testwait.Receive(t, "the close", done); !errors.Is(got.err, ErrActorUIDBound) {
			t.Fatalf("the close after the bind = %s for %q, %v; want ErrActorUIDBound", got.owner.IntendedState, got.owner.DeleteReason, got.err)
		}
		if read, _, err := st.ActorOwnerByUID(ctx, testProject, "uid-1"); err != nil || read.DeletedAt != nil || read.IntendedState != ActorRunning || read.Revision != 2 {
			t.Fatalf("the bound record after the refused close = %s, deleted at %v, revision %d, %v; want it running and open at revision 2",
				read.IntendedState, read.DeletedAt, read.Revision, err)
		}
	})
}

// A change over the revision it read waits for a close that holds the record's lock, and then finds the record closed.
// Without the lock, it reads the record before the close commits, and writes over the closed record.
func TestAChangeOverARevisionThatACloseEndsFindsTheRecordClosed(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1")
	boundActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"), "uid-1")
	deleting := intendDeleted(t, st, "uid-1", ActorDeleteCleanup)
	commit := holdWrite(t, st, "the close", func(ctx context.Context) error {
		_, err := st.MarkActorDeleted(ctx, testProject, "uid-1")
		return err
	})
	done := inBackground(func() (ActorOwner, error) {
		return st.ChangeActorOwner(ctx, testProject, "uid-1", deleting.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
			state.TransitionPhase = "delete-wait"
			return state, nil
		})
	})
	waitsBehindTheHeldWrite(t, st, "the change", done)
	if err := commit(); err != nil {
		t.Fatalf("commit the close: %v", err)
	}
	if got := testwait.Receive(t, "the change", done); !errors.Is(got.err, ErrActorDeleted) {
		t.Fatalf("the change over revision %d after the close = %q at revision %d, %v; want ErrActorDeleted",
			deleting.Revision, got.owner.TransitionPhase, got.owner.Revision, got.err)
	}
	if read, _, err := st.ActorOwnerByUID(ctx, testProject, "uid-1"); err != nil || read.DeletedAt == nil || read.TransitionPhase != "" || read.Revision != deleting.Revision+1 {
		t.Fatalf("the record after the close and the change = phase %q, deleted at %v, revision %d, %v; want it as the close wrote it, at revision %d",
			read.TransitionPhase, read.DeletedAt, read.Revision, err, deleting.Revision+1)
	}
}

// Two changes over one revision: the second waits for the first's lock of the record, and then finds the record at the
// next revision. It refuses with ErrActorOwnerChanged and never runs its change. Without the revision check it would
// run its change and write over the first.
func TestTheSecondOfTwoChangesOverOneRevisionRefusesWithoutRunningItsChange(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1")
	bound := boundActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"), "uid-1")
	commit := holdWrite(t, st, "the first change", func(ctx context.Context) error {
		_, err := st.ChangeActorOwner(ctx, testProject, "uid-1", bound.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
			state.TransitionPhase = "first"
			return state, nil
		})
		return err
	})
	var secondRan atomic.Bool
	done := inBackground(func() (ActorOwner, error) {
		return st.ChangeActorOwner(ctx, testProject, "uid-1", bound.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
			secondRan.Store(true)
			state.TransitionPhase = "second"
			return state, nil
		})
	})
	waitsBehindTheHeldWrite(t, st, "the second change", done)
	if err := commit(); err != nil {
		t.Fatalf("commit the first change: %v", err)
	}
	if got := testwait.Receive(t, "the second change", done); !errors.Is(got.err, ErrActorOwnerChanged) || secondRan.Load() {
		t.Fatalf("the second change over revision %d after the first committed = phase %q at revision %d, %v, its change ran: %t; want ErrActorOwnerChanged and its change not run",
			bound.Revision, got.owner.TransitionPhase, got.owner.Revision, got.err, secondRan.Load())
	}
	if read, _, err := st.ActorOwnerByUID(ctx, testProject, "uid-1"); err != nil || read.TransitionPhase != "first" || read.Revision != bound.Revision+1 {
		t.Fatalf("the record after both changes = phase %q at revision %d, %v; want the first change's, at revision %d",
			read.TransitionPhase, read.Revision, err, bound.Revision+1)
	}
}

// Inside a fact, a reservation joins the fact's transaction: when the fact rolls back, the reservation goes with it,
// and the owner and the name are free again.
func TestAReservationInsideAFactThatRollsBackIsGone(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1")
	failure := errors.New("the fact fails after the reservation")
	var reserved ActorOwner
	var inserted bool
	err := TransactScoped(ctx, st.pool, "reserve the actor of TEST-1 and fail", treelock.Exclusive(), func(ctx context.Context, _ pgx.Tx) error {
		var err error
		if reserved, inserted, err = st.ReserveActorOwner(ctx, issueActor("TEST-1", "test-1-aaaaaaaa")); err != nil {
			return err
		}
		return failure
	})
	if !errors.Is(err, failure) || !inserted || reserved.Name != "test-1-aaaaaaaa" {
		t.Fatalf("the fact = %v after it reserved %q, inserted %v; want the fact's failure after the reservation was written", err, reserved.Name, inserted)
	}
	if live, ok, err := st.LiveActorOwner(ctx, testProject, ActorOwnerIssue, "TEST-1"); err != nil || ok {
		t.Fatalf("the live actor of TEST-1 after the fact rolled back = %q, found %v, %v; want none", live.Name, ok, err)
	}
	if got := rowsAsText(t, st, `select count(*)::text from actor_owners`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("the count of records after the fact rolled back is %v, want 0", got)
	}
	reserveActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"))
}

func TestAFactThatHoldsTreesWritesActorOwnersOnlyOnceItRunsExclusive(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	putActorIssues(t, st, testProject, "TEST-1")
	controller := boundActor(t, st, controllerActor("controller-aaaaaaaa"), "uid-c")
	if _, err := st.ChangeActorOwner(ctx, testProject, "uid-c", controller.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
		state.TransitionID, state.TransitionPhase = "", ""
		return state, nil
	}); err != nil {
		t.Fatalf("change the controller's record outside a fact: %v", err)
	}
	deletedActor(t, st, "uid-c", ActorDeleteCleanup)

	inFact := func(what string, write func(ctx context.Context, tx pgx.Tx) error) {
		t.Helper()
		var attempts []error
		err := TransactScoped(ctx, st.pool, what, treelock.ForTrees("TEST-1"), func(ctx context.Context, tx pgx.Tx) error {
			err := write(ctx, tx)
			attempts = append(attempts, err)
			return err
		})
		var pgErr *pgconn.PgError
		if err != nil || len(attempts) != 2 || !errors.As(attempts[0], &pgErr) || pgErr.Code != "LGT01" || attempts[1] != nil {
			t.Errorf("%s in a fact that holds the tree TEST-1 = %v after the attempts %v; want the fence's refusal (LGT01), then the write under the exclusive barrier",
				what, err, attempts)
		}
	}
	issue := issueActor("TEST-1", "test-1-aaaaaaaa")
	inFact("reserve the actor of TEST-1, whose tree the fact holds", func(ctx context.Context, _ pgx.Tx) error {
		_, _, err := st.ReserveActorOwner(ctx, issue)
		return err
	})
	inFact("bind the UID of the actor of TEST-1", func(ctx context.Context, _ pgx.Tx) error {
		_, err := st.BindActorUID(ctx, testProject, issue.Atespace, issue.Name, "uid-1")
		return err
	})
	changes := 0
	inFact("intend the actor of TEST-1 deleted", func(ctx context.Context, _ pgx.Tx) error {
		read, _, err := st.ActorOwnerByUID(ctx, testProject, "uid-1")
		if err != nil {
			return err
		}
		_, err = st.ChangeActorOwner(ctx, testProject, "uid-1", read.Revision, func(state ActorOwnerState) (ActorOwnerState, error) {
			changes++
			state.IntendedState, state.DeleteReason, state.TransitionPhase = ActorDeleted, ActorDeleteCleanup, "policy"
			return state, nil
		})
		return err
	})
	if changes != 2 {
		t.Errorf("the change's function ran %d times in the fact, want 2: once before the fence refused the write, and once under the exclusive barrier", changes)
	}
	inFact("mark the actor of TEST-1 deleted", func(ctx context.Context, _ pgx.Tx) error {
		_, err := st.MarkActorDeleted(ctx, testProject, "uid-1")
		return err
	})
	next := controllerActor("controller-bbbbbbbb")
	inFact("reserve the controller's next actor", func(ctx context.Context, _ pgx.Tx) error {
		_, _, err := st.ReserveActorOwner(ctx, next)
		return err
	})
	inFact("close the controller's record with no UID", func(ctx context.Context, _ pgx.Tx) error {
		_, err := st.CloseUnboundActorOwner(ctx, testProject, next.Atespace, next.Name)
		return err
	})
	if read, _, err := st.ActorOwnerByUID(ctx, testProject, "uid-1"); err != nil || read.TransitionPhase != "" || read.DeletedAt == nil {
		t.Fatalf("the record of the actor of TEST-1 after the facts = %+v, %v; want it closed", read, err)
	}

	reads := 0
	if err := TransactScoped(ctx, st.pool, "read the actor owner records", treelock.ForTrees("TEST-1"), func(ctx context.Context, tx pgx.Tx) error {
		reads++
		if _, err := st.ActorOwners(ctx, testProject); err != nil {
			return err
		}
		if _, _, err := st.LiveActorOwner(ctx, testProject, ActorOwnerIssue, "TEST-1"); err != nil {
			return err
		}
		_, _, err := st.ActorOwnerByUID(ctx, testProject, "uid-1")
		return err
	}); err != nil || reads != 1 {
		t.Fatalf("the reads in a fact that holds the tree TEST-1 = %v after %d attempts; want them read in the first", err, reads)
	}

	reserveActor(t, st, issueActor("TEST-1", "test-1-bbbbbbbb"))
	inFact("delete the closed records", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from actor_owners where deleted_at is not null`)
		return err
	})
	if got := rowsAsText(t, st, `select actor_name from actor_owners order by actor_name`); !slices.Equal(got, []string{"test-1-bbbbbbbb"}) {
		t.Fatalf("the records after the delete are %q, want the live test-1-bbbbbbbb alone", got)
	}
	inFact("truncate the table", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `truncate actor_owners`)
		return err
	})
	if got := rowsAsText(t, st, `select count(*)::text from actor_owners`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("the count of records after the truncate is %v, want 0", got)
	}
}
