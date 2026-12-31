package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func issueActor(key, name string) ActorOwner {
	return ActorOwner{Atespace: "legion-test", Name: name, Project: testProject, Kind: ActorOwnerIssue, Key: key, Tree: key,
		Template: "legion-actor", Repository: "acme/widgets", IntendedState: ActorRunning, TransitionID: "create-" + name,
		TransitionPhase: "create"}
}

func controllerActor(name string) ActorOwner {
	owner := issueActor(testProject, name)
	owner.Kind, owner.Tree, owner.Repository = ActorOwnerController, "", ""
	return owner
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
	started := time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC)
	first := issueActor("TEST-1", "test-1-aaaaaaaa")
	first.TransitionStartedAt = &started
	reserved := reserveActor(t, st, first)
	if reserved.UID != "" || reserved.Revision != 1 || reserved.Tree != "TEST-1" || reserved.Template != "legion-actor" ||
		reserved.Repository != "acme/widgets" || reserved.IntendedState != ActorRunning || reserved.TransitionID != "create-test-1-aaaaaaaa" ||
		reserved.TransitionPhase != "create" || reserved.TransitionStartedAt == nil || !reserved.TransitionStartedAt.Equal(started) ||
		reserved.DeletedAt != nil || reserved.CreatedAt.IsZero() {
		t.Fatalf("the reservation wrote %+v, want the actor as given at revision 1 with no UID", reserved)
	}

	again, inserted, err := st.ReserveActorOwner(ctx, issueActor("TEST-1", "test-1-bbbbbbbb"))
	if err != nil || inserted || again.Name != first.Name {
		t.Fatalf("a second reservation for TEST-1 = %q, inserted %v, %v; want the first actor %q and nothing written", again.Name, inserted, err, first.Name)
	}
	if _, inserted, err := st.ReserveActorOwner(ctx, issueActor("TEST-2", first.Name)); !errors.Is(err, ErrActorNameTaken) || inserted {
		t.Fatalf("a reservation of the first actor's name for TEST-2 = inserted %v, %v; want ErrActorNameTaken", inserted, err)
	}
	withUID := issueActor("TEST-3", "test-3-aaaaaaaa")
	withUID.UID = "uid-3"
	deleted := issueActor("TEST-3", "test-3-aaaaaaaa")
	deleted.IntendedState = ActorDeleted
	noTree := issueActor("TEST-3", "test-3-aaaaaaaa")
	noTree.Tree = ""
	treedController := controllerActor("controller-aaaaaaaa")
	treedController.Tree = "TEST-3"
	for _, refused := range []struct {
		what   string
		owner  ActorOwner
		reason string
	}{
		{"a reservation that holds a UID", withUID, "so it holds no UID"},
		{"a reservation intended deleted", deleted, "so it is not intended deleted"},
		{"an issue's actor with no tree", noTree, "names the root of the issue's tree"},
		{"a controller's actor with a tree", treedController, "serves no tree"},
		{"a reservation with no atespace", ActorOwner{Name: "test-3-aaaaaaaa", Project: testProject, Kind: ActorOwnerIssue, Key: "TEST-3", Tree: "TEST-3"},
			"needs the actor's atespace and name"},
		{"a reservation with no owner's key", ActorOwner{Atespace: "legion-test", Name: "test-3-aaaaaaaa", Project: testProject, Kind: ActorOwnerIssue},
			"needs the project and the key"},
		{"a reservation of another kind", ActorOwner{Atespace: "legion-test", Name: "test-3-aaaaaaaa", Project: testProject, Kind: "task", Key: "TEST-3",
			Tree: "TEST-3", Template: "legion-actor", IntendedState: ActorRunning}, "actor_owners_owner_kind_check"},
		{"a reservation with no intent stated", ActorOwner{Atespace: "legion-test", Name: "test-3-aaaaaaaa", Project: testProject, Kind: ActorOwnerIssue,
			Key: "TEST-3", Tree: "TEST-3", Template: "legion-actor"}, "actor_owners_intended_state_check"},
	} {
		if _, inserted, err := st.ReserveActorOwner(ctx, refused.owner); err == nil || inserted || !strings.Contains(err.Error(), refused.reason) {
			t.Errorf("%s = inserted %v, %v; want a refusal that says %q", refused.what, inserted, err, refused.reason)
		}
	}
	if owners, err := st.ActorOwners(ctx, testProject); err != nil || !slices.Equal(actorNames(owners), []string{first.Name}) {
		t.Fatalf("the records after the reservations are %q, %v; want the first actor alone", actorNames(owners), err)
	}
}

// The reservation's insert meets the owner's live record and writes nothing. The record is then intended deleted
// before the reservation reads it, so the name is free and the owner has no live record: the reservation inserts
// again. An after-statement trigger holds the reservation between its insert and its read.
func TestAReservationWhoseConflictIsGoneWhenItReadsInsertsItsOwnRecord(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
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
	if _, err := conn.Exec(ctx, `update actor_owners set intended_state = 'deleted' where actor_name = $1`, first.Name); err != nil {
		t.Fatalf("intend the first actor deleted: %v", err)
	}
	if _, err := conn.Exec(ctx, `select pg_advisory_unlock(7316031637)`); err != nil {
		t.Fatalf("let the reservation go on: %v", err)
	}
	got := testwait.Receive(t, "the reservation", done)
	if got.err != nil || !got.inserted || got.owner.Name != "test-1-bbbbbbbb" {
		t.Fatalf("the reservation whose conflict was intended deleted before it read it = %q, inserted %v, %v; want its own record inserted",
			got.owner.Name, got.inserted, got.err)
	}
}

func TestConcurrentReservationsOfOneOwnerKeepOneLiveRecord(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"commit", "rollback"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := t.Context()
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
			if _, err := other.Exec(ctx, `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, tree, template, intended_state)
				values ('legion-test', 'test-1-aaaaaaaa', $1, 'issue', 'TEST-1', 'TEST-1', 'legion-actor', 'running')`, testProject); err != nil {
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
	if _, err := st.BindActorUID(ctx, testProject, owner.Atespace, owner.Name, ""); err == nil {
		t.Fatal("an empty UID was accepted, want it refused")
	}
}

func TestActorOwnerByUIDAndLiveActorOwnerReadTheRecord(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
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
	if _, err := st.MarkActorDeleted(ctx, testProject, "uid-1", ActorDeleteCleanup); err != nil {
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
			_, err := st.ChangeActorOwner(ctx, other, "uid-1", bound.Revision, func(owner *ActorOwner) error {
				owner.TransitionPhase = "policy"
				return nil
			})
			return err
		}},
		{"a deletion", func() error { _, err := st.MarkActorDeleted(ctx, other, "uid-1", ActorDeleteCleanup); return err }},
		{"a UID", func() error {
			_, err := st.BindActorUID(ctx, other, unbound.Atespace, unbound.Name, "uid-2")
			return err
		}},
		{"a close of the record with no UID", func() error {
			_, err := st.CloseUnboundActorOwner(ctx, other, unbound.Atespace, unbound.Name, ActorDeleteCleanup)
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
	boundActor(t, st, issueActor("TEST-2", "test-2-aaaaaaaa"), "uid-2")
	deleting := boundActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"), "uid-1")
	if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", deleting.Revision, func(owner *ActorOwner) error {
		owner.IntendedState, owner.DeleteReason, owner.TransitionID, owner.TransitionPhase = ActorDeleted, ActorDeleteCleanup, "delete-1", "delete"
		return nil
	}); err != nil {
		t.Fatalf("record the deletion of TEST-1's first actor: %v", err)
	}
	boundActor(t, st, issueActor("TEST-1", "test-1-bbbbbbbb"), "uid-1b")
	boundActor(t, st, issueActor("TEST-3", "test-3-aaaaaaaa"), "uid-3")
	if _, err := st.MarkActorDeleted(ctx, testProject, "uid-3", ActorDeleteRescued); err != nil {
		t.Fatalf("mark TEST-3's actor deleted: %v", err)
	}
	boundActor(t, st, controllerActor("controller-aaaaaaaa"), "uid-c")
	other := issueActor("OTHER-1", "other-1-aaaaaaaa")
	other.Project, other.Atespace = "OTHER", "legion-other"
	boundActor(t, st, other, "uid-o")

	owners, err := st.ActorOwners(ctx, testProject)
	want := []string{"controller-aaaaaaaa", "test-1-aaaaaaaa", "test-1-bbbbbbbb", "test-2-aaaaaaaa"}
	if err != nil || !slices.Equal(actorNames(owners), want) {
		t.Fatalf("the actors of %s = %q, %v; want %q: every record but the closed one of TEST-3 and the other project's", testProject, actorNames(owners), err, want)
	}
	if owners[1].IntendedState != ActorDeleted || owners[1].DeletedAt != nil {
		t.Fatalf("the actor whose deletion is not confirmed reads %s, deleted at %v; want intended deleted and no deletion time", owners[1].IntendedState, owners[1].DeletedAt)
	}
	if none, err := st.ActorOwners(ctx, "NONE"); err != nil || len(none) != 0 {
		t.Fatalf("the actors of a project with none = %q, %v; want none", actorNames(none), err)
	}
}

func TestChangeActorOwnerWritesOnlyOverTheRevisionItRead(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	bound := boundActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"), "uid-1")
	timer := time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)
	changed, err := st.ChangeActorOwner(ctx, testProject, "uid-1", bound.Revision, func(owner *ActorOwner) error {
		owner.IntendedState, owner.TransitionID, owner.TransitionPhase, owner.TransitionStartedAt = ActorSuspended, "suspend-1", "suspend", nil
		owner.EarliestTimerAt, owner.SuspendedSince, owner.SuspendedSeconds = &timer, &timer, 7
		owner.Template, owner.Repository = "legion-actor-2", "acme/gadgets"
		return nil
	})
	if err != nil {
		t.Fatalf("change the record at its revision: %v", err)
	}
	if changed.Revision != bound.Revision+1 || changed.IntendedState != ActorSuspended || changed.TransitionID != "suspend-1" ||
		changed.TransitionPhase != "suspend" || changed.TransitionStartedAt != nil || changed.EarliestTimerAt == nil ||
		!changed.EarliestTimerAt.Equal(timer) || changed.SuspendedSince == nil || !changed.SuspendedSince.Equal(timer) ||
		changed.SuspendedSeconds != 7 || changed.Template != "legion-actor-2" || changed.Repository != "acme/gadgets" || changed.UID != "uid-1" {
		t.Fatalf("the change wrote %+v, want the changed fields at revision %d", changed, bound.Revision+1)
	}

	if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", bound.Revision, func(owner *ActorOwner) error {
		owner.IntendedState = ActorRunning
		return nil
	}); !errors.Is(err, ErrActorOwnerChanged) {
		t.Fatalf("a change over the stale revision %d = %v, want ErrActorOwnerChanged", bound.Revision, err)
	}
	for name, change := range map[string]func(*ActorOwner){
		"the atespace":   func(owner *ActorOwner) { owner.Atespace = "legion-other" },
		"the name":       func(owner *ActorOwner) { owner.Name = "test-1-bbbbbbbb" },
		"the UID":        func(owner *ActorOwner) { owner.UID = "uid-2" },
		"the project":    func(owner *ActorOwner) { owner.Project = "OTHER" },
		"the owner kind": func(owner *ActorOwner) { owner.Kind = ActorOwnerController },
		"the key":        func(owner *ActorOwner) { owner.Key = "TEST-2" },
		"the deletion":   func(owner *ActorOwner) { owner.DeletedAt = &timer },
		"the revision":   func(owner *ActorOwner) { owner.Revision = 9 },
		"the creation":   func(owner *ActorOwner) { owner.CreatedAt = owner.CreatedAt.Add(time.Second) },
		"the last write": func(owner *ActorOwner) { owner.UpdatedAt = owner.UpdatedAt.Add(time.Second) },
	} {
		if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", changed.Revision, func(owner *ActorOwner) error {
			change(owner)
			return nil
		}); !errors.Is(err, ErrActorOwnerFixed) {
			t.Errorf("a change of %s = %v, want ErrActorOwnerFixed", name, err)
		}
	}
	refusal := errors.New("the transition is not due")
	if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", changed.Revision, func(owner *ActorOwner) error {
		owner.IntendedState = ActorRunning
		return refusal
	}); !errors.Is(err, refusal) {
		t.Fatalf("a change that returns an error = %v, want that error", err)
	}
	if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", changed.Revision, func(owner *ActorOwner) error {
		owner.IntendedState, owner.DeleteReason = ActorDeleted, "lost"
		return nil
	}); !errors.Is(err, ErrUnknownActorDeleteReason) {
		t.Fatalf("a change to the unknown delete reason lost = %v, want ErrUnknownActorDeleteReason", err)
	}
	if read, _, err := st.ActorOwnerByUID(ctx, testProject, "uid-1"); err != nil || read.Revision != changed.Revision || read.IntendedState != ActorSuspended {
		t.Fatalf("the record after the refused changes = revision %d, %s, %v; want revision %d, suspended", read.Revision, read.IntendedState, err, changed.Revision)
	}
	if _, err := st.ChangeActorOwner(ctx, testProject, "uid-0", 1, func(*ActorOwner) error { return nil }); !errors.Is(err, ErrNoActorOwner) {
		t.Fatalf("a change of an actor with no record = %v, want ErrNoActorOwner", err)
	}
}

func TestChangeActorOwnerKeepsARecordIntendedDeletedDeleted(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	bound := boundActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"), "uid-1")
	deleting, err := st.ChangeActorOwner(ctx, testProject, "uid-1", bound.Revision, func(owner *ActorOwner) error {
		owner.IntendedState, owner.DeleteReason, owner.TransitionID, owner.TransitionPhase = ActorDeleted, ActorDeleteCleanup, "delete-1", "delete"
		return nil
	})
	if err != nil {
		t.Fatalf("intend the actor deleted: %v", err)
	}
	for _, state := range []ActorIntendedState{ActorRunning, ActorSuspended} {
		if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", deleting.Revision, func(owner *ActorOwner) error {
			owner.IntendedState = state
			return nil
		}); !errors.Is(err, ErrActorRevived) {
			t.Fatalf("a change of the record intended deleted to %s = %v, want ErrActorRevived", state, err)
		}
	}
	next := reserveActor(t, st, issueActor("TEST-1", "test-1-bbbbbbbb"))
	if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", deleting.Revision, func(owner *ActorOwner) error {
		owner.IntendedState = ActorRunning
		return nil
	}); !errors.Is(err, ErrActorRevived) {
		t.Fatalf("a change of the record intended deleted to running, beside the owner's new live record = %v, want ErrActorRevived", err)
	}
	for _, reason := range []ActorDeleteReason{ActorDeleteRescued, ""} {
		if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", deleting.Revision, func(owner *ActorOwner) error {
			owner.DeleteReason = reason
			return nil
		}); !errors.Is(err, ErrActorDeleteReason) {
			t.Fatalf("a change of the delete reason of the record intended deleted for cleanup to %q = %v, want ErrActorDeleteReason", reason, err)
		}
	}
	kept, err := st.ChangeActorOwner(ctx, testProject, "uid-1", deleting.Revision, func(owner *ActorOwner) error {
		owner.TransitionPhase = "delete-wait"
		return nil
	})
	if err != nil || kept.IntendedState != ActorDeleted || kept.DeleteReason != ActorDeleteCleanup || kept.TransitionPhase != "delete-wait" {
		t.Fatalf("a change that keeps the record intended deleted = %s for %q, %q, %v; want it written, still for cleanup",
			kept.IntendedState, kept.DeleteReason, kept.TransitionPhase, err)
	}
	if live, ok, err := st.LiveActorOwner(ctx, testProject, ActorOwnerIssue, "TEST-1"); err != nil || !ok || live.Name != next.Name {
		t.Fatalf("the live actor of TEST-1 = %q, found %v, %v; want %s", live.Name, ok, err, next.Name)
	}
}

func TestMarkActorDeletedClosesTheRecordAndLetsTheOwnerHaveANewActor(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	bound := boundActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"), "uid-1")
	suspendedSince, timer := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	suspended, err := st.ChangeActorOwner(ctx, testProject, "uid-1", bound.Revision, func(owner *ActorOwner) error {
		owner.IntendedState, owner.SuspendedSince, owner.SuspendedSeconds, owner.EarliestTimerAt = ActorSuspended, &suspendedSince, 7, &timer
		return nil
	})
	if err != nil {
		t.Fatalf("suspend the actor: %v", err)
	}
	for _, reason := range []ActorDeleteReason{"lost", ""} {
		if _, err := st.MarkActorDeleted(ctx, testProject, "uid-1", reason); !errors.Is(err, ErrUnknownActorDeleteReason) {
			t.Fatalf("a deletion for the reason %q = %v, want ErrUnknownActorDeleteReason", reason, err)
		}
	}
	marked, err := st.MarkActorDeleted(ctx, testProject, "uid-1", ActorDeleteCleanup)
	if err != nil {
		t.Fatalf("mark the actor deleted: %v", err)
	}
	if marked.IntendedState != ActorDeleted || marked.DeleteReason != ActorDeleteCleanup || marked.DeletedAt == nil ||
		marked.TransitionID != "" || marked.TransitionPhase != "" || marked.TransitionStartedAt != nil || marked.Revision != suspended.Revision+1 {
		t.Fatalf("the deletion wrote %+v, want intended deleted for cleanup, a deletion time, no transition, revision %d", marked, suspended.Revision+1)
	}
	if marked.SuspendedSince != nil || marked.EarliestTimerAt != nil || marked.SuspendedSeconds < 7+3600-120 || marked.SuspendedSeconds > 7+3600+120 {
		t.Fatalf("the deletion left suspended since %v, timer %v and %d seconds suspended; want neither time, and the hour suspended added to the 7 seconds",
			marked.SuspendedSince, marked.EarliestTimerAt, marked.SuspendedSeconds)
	}
	if again, err := st.MarkActorDeleted(ctx, testProject, "uid-1", ActorDeleteCleanup); err != nil || again.Revision != marked.Revision || !again.DeletedAt.Equal(*marked.DeletedAt) {
		t.Fatalf("the same deletion again = revision %d, %v; want no change from revision %d", again.Revision, err, marked.Revision)
	}
	if _, err := st.MarkActorDeleted(ctx, testProject, "uid-1", ActorDeleteRescued); !errors.Is(err, ErrActorDeleteReason) {
		t.Fatalf("the deletion for another reason = %v, want ErrActorDeleteReason", err)
	}
	if _, err := st.ChangeActorOwner(ctx, testProject, "uid-1", marked.Revision, func(owner *ActorOwner) error {
		owner.TransitionPhase = "after"
		return nil
	}); !errors.Is(err, ErrActorDeleted) {
		t.Fatalf("a change of the closed record = %v, want ErrActorDeleted", err)
	}
	if _, err := st.MarkActorDeleted(ctx, testProject, "uid-0", ActorDeleteCleanup); !errors.Is(err, ErrNoActorOwner) {
		t.Fatalf("the deletion of an actor with no record = %v, want ErrNoActorOwner", err)
	}
	next := reserveActor(t, st, issueActor("TEST-1", "test-1-bbbbbbbb"))
	if live, ok, err := st.LiveActorOwner(ctx, testProject, ActorOwnerIssue, "TEST-1"); err != nil || !ok || live.Name != next.Name {
		t.Fatalf("the live actor of TEST-1 after the new reservation = %q, found %v, %v; want %s", live.Name, ok, err, next.Name)
	}

	intended := boundActor(t, st, issueActor("TEST-2", "test-2-aaaaaaaa"), "uid-2")
	if _, err := st.ChangeActorOwner(ctx, testProject, "uid-2", intended.Revision, func(owner *ActorOwner) error {
		owner.IntendedState, owner.DeleteReason, owner.TransitionID, owner.TransitionPhase = ActorDeleted, ActorDeleteRescued, "delete-2", "delete"
		return nil
	}); err != nil {
		t.Fatalf("record the rescued deletion before the call: %v", err)
	}
	if _, err := st.MarkActorDeleted(ctx, testProject, "uid-2", ActorDeleteCleanup); !errors.Is(err, ErrActorDeleteReason) {
		t.Fatalf("a cleanup deletion of an actor recorded for a rescued deletion = %v, want ErrActorDeleteReason", err)
	}
	if done, err := st.MarkActorDeleted(ctx, testProject, "uid-2", ActorDeleteRescued); err != nil || done.DeletedAt == nil || done.TransitionID != "" {
		t.Fatalf("the confirmed rescued deletion = %+v, %v; want a deletion time and no transition", done, err)
	}
}

func TestCloseUnboundActorOwnerClosesOnlyARecordThatNeverGotAUID(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	bound := boundActor(t, st, issueActor("TEST-2", "test-2-aaaaaaaa"), "uid-2")
	if _, err := st.CloseUnboundActorOwner(ctx, testProject, bound.Atespace, bound.Name, ActorDeleteCleanup); !errors.Is(err, ErrActorUIDBound) {
		t.Fatalf("a close of the record that holds the UID uid-2 = %v, want ErrActorUIDBound: its actor may exist", err)
	}
	if read, _, err := st.ActorOwnerByUID(ctx, testProject, "uid-2"); err != nil || read.DeletedAt != nil || read.IntendedState != ActorRunning || read.Revision != bound.Revision {
		t.Fatalf("the bound record after the refused close = %s, deleted at %v, revision %d, %v; want it unchanged", read.IntendedState, read.DeletedAt, read.Revision, err)
	}

	unbound := reserveActor(t, st, issueActor("TEST-1", "test-1-aaaaaaaa"))
	for _, reason := range []ActorDeleteReason{"lost", ""} {
		if _, err := st.CloseUnboundActorOwner(ctx, testProject, unbound.Atespace, unbound.Name, reason); !errors.Is(err, ErrUnknownActorDeleteReason) {
			t.Fatalf("a close for the reason %q = %v, want ErrUnknownActorDeleteReason", reason, err)
		}
	}
	closed, err := st.CloseUnboundActorOwner(ctx, testProject, unbound.Atespace, unbound.Name, ActorDeleteCleanup)
	if err != nil || closed.UID != "" || closed.IntendedState != ActorDeleted || closed.DeleteReason != ActorDeleteCleanup || closed.DeletedAt == nil ||
		closed.TransitionID != "" || closed.TransitionPhase != "" || closed.Revision != unbound.Revision+1 {
		t.Fatalf("the close of the record with no UID = %+v, %v; want it closed for cleanup with no transition at revision %d", closed, err, unbound.Revision+1)
	}
	if live, ok, err := st.LiveActorOwner(ctx, testProject, ActorOwnerIssue, "TEST-1"); err != nil || ok {
		t.Fatalf("the live actor of TEST-1 after the close = %q, found %v, %v; want none", live.Name, ok, err)
	}
	if owners, err := st.ActorOwners(ctx, testProject); err != nil || !slices.Equal(actorNames(owners), []string{bound.Name}) {
		t.Fatalf("the records after the close = %q, %v; want %s alone", actorNames(owners), err, bound.Name)
	}
	if again, err := st.CloseUnboundActorOwner(ctx, testProject, unbound.Atespace, unbound.Name, ActorDeleteCleanup); err != nil || again.Revision != closed.Revision {
		t.Fatalf("the same close again = revision %d, %v; want no change from revision %d", again.Revision, err, closed.Revision)
	}
	if _, err := st.CloseUnboundActorOwner(ctx, testProject, unbound.Atespace, unbound.Name, ActorDeleteRescued); !errors.Is(err, ErrActorDeleteReason) {
		t.Fatalf("the close for another reason = %v, want ErrActorDeleteReason", err)
	}
	if _, err := st.BindActorUID(ctx, testProject, unbound.Atespace, unbound.Name, "uid-1"); !errors.Is(err, ErrActorDeleted) {
		t.Fatalf("a UID bound to the closed record = %v, want ErrActorDeleted", err)
	}
	if _, err := st.CloseUnboundActorOwner(ctx, testProject, unbound.Atespace, "test-9-aaaaaaaa", ActorDeleteCleanup); !errors.Is(err, ErrNoActorOwner) {
		t.Fatalf("a close of an actor with no record = %v, want ErrNoActorOwner", err)
	}
	reserveActor(t, st, issueActor("TEST-1", "test-1-bbbbbbbb"))
}

func TestAFactThatHoldsTreesWritesActorOwnersOnlyOnceItRunsExclusive(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	controller := boundActor(t, st, controllerActor("controller-aaaaaaaa"), "uid-c")
	if _, err := st.ChangeActorOwner(ctx, testProject, "uid-c", controller.Revision, func(owner *ActorOwner) error {
		owner.TransitionID, owner.TransitionPhase = "", ""
		return nil
	}); err != nil {
		t.Fatalf("change the controller's record outside a fact: %v", err)
	}
	if _, err := st.MarkActorDeleted(ctx, testProject, "uid-c", ActorDeleteCleanup); err != nil {
		t.Fatalf("mark the controller's actor deleted outside a fact: %v", err)
	}

	inFact := func(what string, write func(ctx context.Context) error) {
		t.Helper()
		var attempts []error
		err := TransactScoped(ctx, st.pool, what, treelock.ForTrees("TEST-1"), func(ctx context.Context, tx pgx.Tx) error {
			err := write(ctx)
			attempts = append(attempts, err)
			return err
		})
		var pgErr *pgconn.PgError
		if err != nil || len(attempts) != 2 || !errors.As(attempts[0], &pgErr) || pgErr.Code != "LGT01" || attempts[1] != nil {
			t.Fatalf("%s in a fact that holds the tree TEST-1 = %v after the attempts %v; want the fence's refusal (LGT01), then the write under the exclusive barrier",
				what, err, attempts)
		}
	}
	issue := issueActor("TEST-1", "test-1-aaaaaaaa")
	inFact("reserve the actor of TEST-1, whose tree the fact holds", func(ctx context.Context) error {
		_, _, err := st.ReserveActorOwner(ctx, issue)
		return err
	})
	inFact("bind the UID of the actor of TEST-1", func(ctx context.Context) error {
		_, err := st.BindActorUID(ctx, testProject, issue.Atespace, issue.Name, "uid-1")
		return err
	})
	inFact("change the record of the actor of TEST-1", func(ctx context.Context) error {
		read, _, err := st.ActorOwnerByUID(ctx, testProject, "uid-1")
		if err != nil {
			return err
		}
		_, err = st.ChangeActorOwner(ctx, testProject, "uid-1", read.Revision, func(owner *ActorOwner) error {
			owner.TransitionPhase = "policy"
			return nil
		})
		return err
	})
	inFact("mark the actor of TEST-1 deleted", func(ctx context.Context) error {
		_, err := st.MarkActorDeleted(ctx, testProject, "uid-1", ActorDeleteCleanup)
		return err
	})
	next := controllerActor("controller-bbbbbbbb")
	inFact("reserve the controller's next actor", func(ctx context.Context) error {
		_, _, err := st.ReserveActorOwner(ctx, next)
		return err
	})
	inFact("close the controller's record with no UID", func(ctx context.Context) error {
		_, err := st.CloseUnboundActorOwner(ctx, testProject, next.Atespace, next.Name, ActorDeleteCleanup)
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
}
