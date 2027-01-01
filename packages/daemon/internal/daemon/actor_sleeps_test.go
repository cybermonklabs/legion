package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A transition keeps the time it started across its phases, the record of an actor that sleeps holds since when,
// and the record of an actor that runs again adds how long it slept.
//
// Control (run first): a record that starts the transition's time again at each phase fails.
func TestASleepKeepsItsTransitionStartAndAddsHowLongTheActorSlept(t *testing.T) {
	t.Parallel()
	start := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	state := sleptState(store.ActorOwnerState{IntendedState: store.ActorRunning},
		actors.Sleep{Suspended: true, Transition: "t-1", Phase: actors.SleepClosing}, start)
	state = sleptState(state, actors.Sleep{Suspended: true, Transition: "t-1", Phase: actors.SleepSuspending}, start.Add(time.Minute))
	if state.TransitionStartedAt == nil || !state.TransitionStartedAt.Equal(start) || state.TransitionPhase != actors.SleepSuspending ||
		state.IntendedState != store.ActorSuspended {
		t.Fatalf("the record in the suspending phase is %+v, want the transition started at %s", state, start)
	}
	slept := start.Add(2 * time.Minute)
	state = sleptState(state, actors.Sleep{Suspended: true}, slept)
	if state.TransitionID != "" || state.TransitionStartedAt != nil || state.SuspendedSince == nil || !state.SuspendedSince.Equal(slept) {
		t.Fatalf("the record of the actor that sleeps is %+v, want no transition, suspended since %s", state, slept)
	}
	state = sleptState(state, actors.Sleep{}, slept.Add(30*time.Minute))
	if state.IntendedState != store.ActorRunning || state.SuspendedSince != nil || state.SuspendedSeconds != 1800 {
		t.Fatalf("the record of the actor that runs again is %+v, want running, 1800 seconds slept", state)
	}
}

// The actor runtime's owner store records a quiet suspend in the store's record of the actor, each phase at the
// record's revision, and reads each issue record intended suspended or in a transition, so that a daemon that
// starts again finds them, with the earliest deadline of the actor that sleeps.
//
// Control (run first): a record that does not keep the deadline gives a boot no wake to arm, and the case fails.
func TestTheActorOwnerStoreRecordsAQuietSuspend(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	putOutboxIssue(t, pool, record.NewStore(), record.Issue{Key: "TEST-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testpg.Project, Tree: "TEST-1", Title: "TEST-1", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	owners := actorOwners{st: st, project: testpg.Project}
	reserved, _, err := owners.Reserve(ctx, actors.Owner{Atespace: "legion-test", Name: "test-1-aaaaaaaa", Kind: actors.OwnerIssue, Key: "TEST-1", Template: "legion-issue"})
	if err != nil {
		t.Fatal(err)
	}
	bound, err := owners.Bind(ctx, "legion-test", reserved.Name, "uid-1")
	if err != nil {
		t.Fatal(err)
	}
	sleeps := func() []actors.OwnerSleep {
		t.Helper()
		found, err := owners.Sleeps(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	held := func() store.ActorOwner {
		t.Helper()
		found, err := st.ActorOwners(ctx, testpg.Project)
		if err != nil {
			t.Fatal(err)
		}
		for _, owner := range found {
			if owner.UID == "uid-1" {
				return owner
			}
		}
		t.Fatal("the store holds no record of uid-1")
		return store.ActorOwner{}
	}
	if found := sleeps(); len(found) != 0 {
		t.Fatalf("Sleeps of a running actor = %+v, want none", found)
	}

	closing, err := owners.RecordSleep(ctx, "uid-1", bound.Revision, actors.Sleep{Suspended: true, Transition: "t-1", Phase: actors.SleepClosing})
	if err != nil || closing.Revision == bound.Revision {
		t.Fatalf("RecordSleep of the transition = %+v, %v; want a new revision", closing, err)
	}
	if _, err := owners.RecordSleep(ctx, "uid-1", bound.Revision, actors.Sleep{}); !errors.Is(err, actors.ErrOwnerChanged) {
		t.Fatalf("RecordSleep at a stale revision = %v, want ErrOwnerChanged", err)
	}
	if found := sleeps(); len(found) != 1 || found[0].Owner.UID != "uid-1" ||
		found[0].Sleep != (actors.Sleep{Suspended: true, Transition: "t-1", Phase: actors.SleepClosing}) {
		t.Fatalf("Sleeps in the transition = %+v, want uid-1 closing in t-1", found)
	}
	started := held().TransitionStartedAt
	if started == nil {
		t.Fatal("the record of the transition holds no start")
	}
	suspending, err := owners.RecordSleep(ctx, "uid-1", closing.Revision, actors.Sleep{Suspended: true, Transition: "t-1", Phase: actors.SleepSuspending})
	if err != nil {
		t.Fatal(err)
	}
	if now := held().TransitionStartedAt; now == nil || !now.Equal(*started) {
		t.Fatalf("the transition started at %v in the suspending phase, want %v kept", now, started)
	}
	deadline := time.Date(2027, 1, 2, 9, 30, 0, 0, time.UTC)
	asleep, err := owners.RecordSleep(ctx, "uid-1", suspending.Revision, actors.Sleep{Suspended: true, Deadline: deadline})
	if err != nil {
		t.Fatal(err)
	}
	if owner := held(); owner.IntendedState != store.ActorSuspended || owner.TransitionID != "" || owner.SuspendedSince == nil ||
		owner.EarliestTimerAt == nil || !owner.EarliestTimerAt.Equal(deadline) {
		t.Fatalf("the record of the actor that sleeps is %+v, want it suspended with the earliest deadline %s", owner.ActorOwnerState, deadline)
	}
	if found := sleeps(); len(found) != 1 || !found[0].Sleep.Suspended || found[0].Sleep.Transition != "" || !found[0].Sleep.Deadline.Equal(deadline) {
		t.Fatalf("Sleeps of the actor that sleeps = %+v, want it suspended with the deadline %s, which a boot arms again", found, deadline)
	}
	if _, err := owners.RecordSleep(ctx, "uid-1", asleep.Revision, actors.Sleep{}); err != nil {
		t.Fatal(err)
	}
	if owner := held(); owner.IntendedState != store.ActorRunning || owner.SuspendedSince != nil || owner.EarliestTimerAt != nil {
		t.Fatalf("the record of the actor that runs again is %+v, want running with no deadline", owner.ActorOwnerState)
	}
	if found := sleeps(); len(found) != 0 {
		t.Fatalf("Sleeps after the wake = %+v, want none", found)
	}
}
