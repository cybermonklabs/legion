package daemon

// The Legion reviewer's point 1 on #5285 at 0259f8af (R7 of #5285): the moment a
// keep of a pod records is the moment after which a turn of the issue owes a read, once that turn
// has ended. A turn that started before the read, and that the reading the keep was decided on did
// not show, must not fall before that moment: its work may not be in the read. So a round's keep
// takes its moment from its read, reads the claims again once the read is made, and moves the
// moment before the start of any turn that runs then (keptMoment). The idle release reads the
// keep's row as its own decline (pods.IdleDecline), and a turn that started after the row's moment
// owes it a read (pods.IdleDecline.TurnedSince). Since dispatch://INFRA-4754 the sweep makes no
// read of a kept pod of its own.

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// keptRoles are the two roles of the kept pod in each case here.
var keptRoles = []claim.Role{claim.RoleImplementer, claim.RoleTester}

// The implementer's turn starts while the round's own read runs, at the moment the read was taken.
// The round, the one the project's controller asked for, keeps the pod over the commit it found,
// and the keep's moment falls before that turn's start, so the idle release owes that turn a read
// once it has ended. Without the move (keptMoment) the moment is the read's own, the turn's start,
// and the turn would owe no read.
func TestAKeptPodsMomentFallsBeforeATurnThatStartedAsItsRoundRead(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	rig.answerControllersRound(keptRoles...)
	var started bool
	rig.rt.OnWorkspaceWork(func() {
		if !started {
			started = true
			rig.envoyTurn(claim.RoleImplementer)
		}
	})
	rig.roundEndsKept("over a workspace that holds an unpushed commit", keptRoles...)
	rig.rt.OnWorkspaceWork(nil)
	if !started {
		t.Fatal("the round read no workspace, so this case proves nothing")
	}
	if reads := rig.workspaceReads(); reads != 1 {
		t.Fatalf("the round read the workspace %d times, want once", reads)
	}

	var decline pods.IdleDecline
	if err := rig.pool.QueryRow(rig.ctx, "select declined_at, checked_at from idle_release_declines where issue = $1",
		podUpdateIssue).Scan(&decline.At, &decline.CheckedAt); err != nil {
		t.Fatalf("read the decline row of %s: %v", podUpdateIssue, err)
	}
	turn := rig.claimOf(claim.RoleImplementer).LastTurnStart
	if turn.IsZero() || !decline.TurnedSince(turn) {
		t.Fatalf("the keep records the moment %s, checked at %s, and the implementer's turn started at %s: want the turn after the keep's moment, so that the idle release owes it a read",
			decline.At, decline.CheckedAt, turn)
	}
}

// The Legion reviewer's point 12: the holder the boot binds (plan.launchRounds, daemon.run) and
// prepareSandbox hands the Sandbox runtime as its RoundPodEnds, LaunchTakes, LaunchTook,
// PauseStopCovers and PauseStopKept forwards each call to what it was bound to, and before it is
// bound keeps every pod, records nothing, refuses nothing, tells nobody, reads no pod as covered by
// a stop of a project's pause and records no keep.
func TestTheLaunchHolderForwardsEachHookItIsBoundTo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	taken := runtime.TakenPod{Issue: podUpdateIssue, PodUID: podUpdatePod, Err: errRoundRead}
	kept := runtime.KeptPod{Issue: podUpdateIssue, PodUID: podUpdatePod, Err: errRoundRead}
	holder := &launchRounds{}
	if ends, err := holder.ends(ctx, "token", podUpdatePod, roundTestRepository); ends || err != nil {
		t.Fatalf("an unbound holder's ends = %t, %v; want the pod kept", ends, err)
	}
	if err := holder.takes(ctx, taken); err != nil {
		t.Fatalf("an unbound holder's takes = %v, want nothing refused", err)
	}
	holder.took(ctx, taken)
	if covered, err := holder.stopCovers(ctx, "token", podUpdateIssue, podUpdatePod); covered.Outcome != runtime.PauseStopNone || err != nil {
		t.Fatalf("an unbound holder's stopCovers = %+v, %v; want no pod covered", covered, err)
	}
	holder.kept(ctx, kept)

	var asked, recorded, told, covers, keeps int
	refused := errors.New("the store refuses the record")
	holder.bind(func(context.Context, claim.Token, string, ghrepo.Repository) (bool, error) { asked++; return true, nil },
		func(context.Context, runtime.TakenPod) error { recorded++; return refused },
		func(context.Context, runtime.TakenPod) { told++ },
		func(context.Context, claim.Token, string, string) (runtime.PauseStopAnswer, error) {
			covers++
			return runtime.PauseStopAnswer{Outcome: runtime.PauseStopReadEveryHead}, nil
		},
		func(context.Context, runtime.KeptPod) { keeps++ })
	if ends, err := holder.ends(ctx, "token", podUpdatePod, roundTestRepository); !ends || err != nil || asked != 1 {
		t.Fatalf("the bound holder's ends = %t, %v after %d readings; want the bound reading's answer, once", ends, err, asked)
	}
	if err := holder.takes(ctx, taken); !errors.Is(err, refused) || recorded != 1 {
		t.Fatalf("the bound holder's takes = %v after %d records; want the bound record's error, once", err, recorded)
	}
	if holder.took(ctx, taken); told != 1 {
		t.Fatalf("the bound holder told %d times, want once", told)
	}
	if covered, err := holder.stopCovers(ctx, "token", podUpdateIssue, podUpdatePod); covered.Outcome != runtime.PauseStopReadEveryHead || err != nil || covers != 1 {
		t.Fatalf("the bound holder's stopCovers = %+v, %v after %d readings; want the bound reading's answer, once", covered, err, covers)
	}
	if holder.kept(ctx, kept); keeps != 1 {
		t.Fatalf("the bound holder recorded %d keeps, want once", keeps)
	}
}
