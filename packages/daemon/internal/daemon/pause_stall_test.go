package daemon

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTheStallBackstopTellsNobodyOfAnAgentThePauseStopped(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	stopped := rig.claim(claim.RoleImplementer, "LEGION-218", backstopBound+time.Hour, true)
	stopped.State, stopped.Locator = supervise.StateQueued, nil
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

func TestPodUpdateTellsNobodyOfARoundWhoseRoleThePauseStopped(t *testing.T) {
	t.Parallel()
	flag := &orderPause{}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused}, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)

	pause := openLegionPause(t, rig.pool, podUpdateStart.Add(time.Minute))
	flag.id.Store(pause)
	rig.handle(claim.RoleImplementer, supervise.RequestEnd{
		Claim: rig.tokens[claim.RoleImplementer], Pause: pause, Reason: "the project is paused",
	})
	rig.awaitClaim(claim.RoleImplementer, "the pause's stop to let its process go", func(c supervise.Claim) bool {
		return c.State == supervise.StateQueued && c.Locator == nil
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
			rig.awaitPosted(claim.RoleImplementer)
			rig.awaitPosted(claim.RoleTester)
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
