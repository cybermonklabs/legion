package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// An agent a project's pause stopped is no stall: its turn ended at the stop, so the record of the
// last step its claim holds names no turn, however old that step is. The stall backstop's sweep
// leaves it alone — no relaunch, no report from its machine, and no notice to its owner.
//
// Two guards keep it so: the sweep posts the backstop only over a claim in StateWorking
// (backstopStalledTurns), and the machine's table ignores the backstop over a suspended claim
// (supervise's onStallBackstop rows). The negative control undoes both: the backstop then ends
// the stopped agent's "turn", brings its session back and tells its owner a worker-stalled notice.
func TestTheStallBackstopTellsNobodyOfAnAgentThePauseStopped(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	stopped := rig.claim(claim.RoleImplementer, "LEGION-218", backstopBound+time.Hour, true)
	stopped.State, stopped.SuspendedBy, stopped.Locator = supervise.StateSuspended, supervise.SuspendedByDaemon, nil
	claims := rig.supervising(stopped)

	rig.sweep(claims)
	rig.settled(stopped)

	if told := rig.reported(); told != 0 {
		t.Fatalf("the machines' reports = %d, want none: an agent the pause stopped is in no turn, so no owner is told of a stall", told)
	}
	if notices := rig.notices(stopped.Issue); len(notices) != 0 {
		t.Fatalf("notices = %+v, want nobody told of a stall", notices)
	}
	if resumes := rig.resumes(stopped.Token); len(resumes) != 0 {
		t.Fatalf("resumes = %d, want the agent the pause stopped left alone", len(resumes))
	}
}

// A round over a pod whose one role a project's pause stopped (suspended by the daemon, its
// process let go) is no stalled round: past its bound it tells nobody — neither the controller nor
// an architect — because the pause stopped the role on purpose and holds every round until its
// resume (podlessRound, roundClock.held).
//
// The negative control is podlessRound's hold check undone: the sweep tells the controller, past
// the bound, that no claim of the issue records a process in a pod.
func TestPodUpdateTellsNobodyOfARoundWhoseRoleThePauseStopped(t *testing.T) {
	t.Parallel()
	flag := &orderPause{}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused}, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)

	pause := openLegionPause(t, rig.pool, podUpdateStart.Add(time.Minute))
	flag.id.Store(pause)
	rig.handle(claim.RoleImplementer, supervise.RequestSuspend{
		Claim: rig.tokens[claim.RoleImplementer], By: supervise.SuspendedByDaemon, Pause: pause, Reason: "the project is paused",
	})
	rig.awaitClaim(claim.RoleImplementer, "the pause's stop to let its process go", func(c supervise.Claim) bool {
		return c.State == supervise.StateSuspended && c.Locator == nil
	})

	rig.clockAt(podUpdateBound.Add(time.Hour))
	rig.tick()
	rig.tick()

	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v of a round whose role the pause stopped", notices)
	}
	if rows := rig.rows(record.OutboxKindNotice); len(rows) != 0 {
		t.Fatalf("an architect was told %d notices of a round whose role the pause stopped, want none", len(rows))
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times over a pod the pause holds", len(calls))
	}
}

// A pause that begins after the sweep's read must still stop the replacement at its last word,
// under the pod's launch turn. Exercise both the process and no-process replacement paths.
func TestTheLastWordRefusesAReplacementWhenTheProjectPauses(t *testing.T) {
	t.Parallel()
	t.Run("through a process", func(t *testing.T) {
		flag := &orderPause{}
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused}, readyWorker(claim.RoleImplementer))
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
		rig.signal(claim.RoleImplementer, "a1b2c3d")
		rig.settleAll()
		entered := false
		rig.rt.HoldReplacePod(func() {
			rig.rt.HoldReplacePod(nil)
			entered = true
			flag.id.Store(1)
		})
		testwait.Eventually(t, "the replacement to reach its last word", func() bool {
			rig.tick()
			return entered
		})
		if refused, made := len(rig.rt.CallsOf("ReplacePodNotDue")), len(rig.replacements()); refused != 1 || made != 0 {
			t.Fatalf("the last word refused %d replacements and made %d, want one refusal and no replacement", refused, made)
		}
		rig.wantRefusedUnderTurn(backgroundNotDueLine, "a project's pause holds the pod")
	})

	t.Run("by issue", func(t *testing.T) {
		flag := &orderPause{}
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused},
			releasedUnasked(claim.RoleImplementer), answeredThenSuspended(claim.RoleTester))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		entered := false
		rig.rt.HoldReplaceIssuePod(func() {
			rig.rt.HoldReplaceIssuePod(nil)
			entered = true
			flag.id.Store(1)
		})
		testwait.Eventually(t, "the replacement by issue to reach its last word", func() bool {
			rig.tick()
			return entered
		})
		if refused, made := len(rig.rt.CallsOf("ReplaceIssuePodNotDue")), len(rig.issueReplacements()); refused != 1 || made != 0 {
			t.Fatalf("the last word refused %d issue replacements and made %d, want one refusal and no replacement", refused, made)
		}
		rig.wantRefusedUnderTurn("supervise: this update round's replacement by issue was no longer due when its pod's launch turn came; nothing was replaced and the round stays open",
			"a project's pause holds the pod")
	})
}
