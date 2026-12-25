package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var errWaitedOut = fmt.Errorf("replace the pod: wait out its pod: %w", context.DeadlineExceeded)

var landedRoles = []claim.Role{claim.RoleImplementer, claim.RoleTester}

func stillThere(r *podUpdateRig) *podUpdateRig {
	r.rt.FailWorkspaceWork(podUpdateIssue, errRoundRead)
	return r
}

func goneWithItsRoles(r *podUpdateRig) *podUpdateRig {
	for _, role := range landedRoles {
		r.displacedInto(role, podUpdateReplacementPod)
	}
	return r
}

func restartedOverIt(r *podUpdateRig) *podUpdateRig {
	next := r.restart()
	next.rt.ScriptSuspendedOver(podUpdatePod)
	next.rt.FailWorkspaceWork(podUpdateIssue, errRoundRead)
	return next
}

func TestAReplacementWhoseSuspensionLandedIsFinishedFromItsOwnRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		drift string
		work  runtime.WorkspaceWork
		after func(*podUpdateRig) *podUpdateRig
		notes int
	}{
		{name: "a_breaking_round_whose_pod_is_still_there", drift: roundBreakingDrift, work: roundUnpushed, after: stillThere, notes: 1},
		{name: "a_breaking_round_whose_pod_is_gone", drift: roundBreakingDrift, work: roundUnpushed, after: goneWithItsRoles, notes: 1},
		{name: "a_breaking_round_after_a_restart", drift: roundBreakingDrift, work: roundUnpushed, after: restartedOverIt, notes: 1},
		{name: "a_round_the_roles_keep_working_under_whose_pod_is_still_there", drift: podUpdateDrift, work: roundClean, after: stillThere},
		{name: "a_round_the_roles_keep_working_under_after_a_restart", drift: podUpdateDrift, work: roundClean, after: restartedOverIt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.rt.ScriptWorkspaceWork(podUpdateIssue, tc.work)
			rig.rt.FailReplacePodAfterItsSuspension(errWaitedOut)
			rig.answerRound(tc.drift, landedRoles...)
			rig.awaitReplacement(1, "for the call whose wait ran out once its suspension landed")
			if reads := rig.workspaceReads(); reads != 1 {
				t.Fatalf("the round read the workspace %d times, want once before its replacement", reads)
			}

			next := tc.after(rig)
			for _, role := range landedRoles {
				next.awaitSwept(role, "its round to end as the replacement it was", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			}
			for range roundSweeps {
				next.tick()
			}
			told := next.architectNotices(record.WorkspaceTakenNotice)
			if len(told) != tc.notes || (tc.notes == 1 && !strings.Contains(told[0].Reason, passedOverCommit)) {
				t.Fatalf("the architect was told %+v, want %d workspace-taken notice(s), naming the commit %s the read before the replacement found",
					told, tc.notes, passedOverCommit)
			}
			if reason, pod := next.keptReason(); reason != "" {
				t.Fatalf("the issue's decline row reads %q of pod %q, want none: a pod its own replacement's suspension took is never kept", reason, pod)
			}
			if kept := next.architectNotices(record.WorkspaceKeptNotice); len(kept) != 0 {
				t.Fatalf("the architect was told the pod stays %+v, want nothing of the kind", kept)
			}
			reads := next.workspaceReads()
			if next == rig {
				reads--
			}
			if reads != 0 {
				t.Fatalf("the workspace of the pod the suspension took was read %d times more, want no read after the replacement's own", reads)
			}
			if again := next.replacements(); next == rig && len(again) != 1 {
				t.Fatalf("the pod was replaced through a process %d times, want the one call whose suspension landed", len(again))
			}
		})
	}
}

func TestAPriorReleasesReplacementSettlesAfterTheSharedSandboxIsDeleted(t *testing.T) {
	t.Parallel()
	for _, takes := range []runtime.Takes{runtime.TakesPod, runtime.TakesVolume} {
		t.Run(string(takes), func(t *testing.T) {
			t.Parallel()
			const role = claim.RoleImplementer
			const uid = "old-shared-sandbox-uid"
			member := readyWorker(role)
			if takes == runtime.TakesPod {
				member = onRecord(answeredThenSuspended(role))
			}
			rig := newPodUpdateRig(t, member)
			token := rig.tokens[role]
			name := sandbox.SandboxName(token)
			api := newIssueSandboxAPI(keptIssueSandbox(name, uid, podUpdateIssue, podUpdateIssue, "Running"))
			pods := issueSandboxRuntime(t, api, rig.st)
			testwait.Eventually(t, "the shared Sandbox to be visible before deletion", func() bool {
				got, present := pods.IssueSandbox(podUpdateIssue)
				return present && got == name
			})

			replacement := store.PodReplacement{Operation: "previous-release", Issue: podUpdateIssue, PodUID: podUpdatePod}
			if takes == runtime.TakesPod {
				replacement.Act = runtime.PodAct(podUpdatePod)
				replacement.Record = fmt.Appendf(nil, `{"round":%q,"reasons":%q,"at":%q,"commits":[%q],"count":1}`,
					podUpdateRound, roundBreakingDrift, podUpdateStart.Format(time.RFC3339), passedOverCommit)
			} else {
				replacement.Act, replacement.WithPod = runtime.VolumeAct(uid), true
				replacement.Record = fmt.Appendf(nil, `{"claim":%q,"why":"the kept volume must be replaced","at":%q,"commits":[%q],"count":1}`,
					token, time.Time{}.Format(time.RFC3339), passedOverCommit)
			}
			if err := rig.st.RecordPodReplacement(rig.ctx, podUpdateProject, replacement, false); err != nil {
				t.Fatalf("save the previous release's replacement: %v", err)
			}
			api.mu.Lock()
			api.deleteLocked("sandboxes", name)
			api.mu.Unlock()
			testwait.Eventually(t, "the shared Sandbox's deletion to reach the runtime", func() bool {
				_, present := pods.IssueSandbox(podUpdateIssue)
				return !present
			})

			rig = rig.restart()
			rig.s.runtime = pods
			claims, err := rig.s.sweepClaims(rig.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				held, err := rig.s.finishReplacements(rig.ctx, claims)
				if err != nil {
					t.Fatal(err)
				}
				if n := rig.replacementRecords(); n != 0 || held[podUpdateIssue] {
					t.Fatalf("recovery after deleting the shared Sandbox left %d replacement records, held issue = %t; want the act settled", n, held[podUpdateIssue])
				}
			}
			rig.settleAll()
			if round := rig.claimOf(role).UpdateRound; round != "" {
				t.Errorf("recovery left update round %q open; want it ended", round)
			}
			notices := rig.architectNotices(record.WorkspaceTakenNotice)
			if len(notices) != 1 || !strings.Contains(notices[0].Reason, passedOverCommit) {
				t.Errorf("the architect was told %+v; want one notice of the commit %s", notices, passedOverCommit)
			}
		})
	}
}

func TestAReplacementRefusedBeforeItsSuspensionReadsTheWorkspaceAgain(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	rig.rt.FailReplacePod(errors.New("the api server refused the suspension"))
	rig.answerRound(roundBreakingDrift, landedRoles...)
	rig.awaitReplacement(1, "for the call the runtime refused")
	for _, role := range landedRoles {
		if c := rig.claimOf(role); c.UpdateRound != podUpdateRound {
			t.Fatalf("the %s records round %q after a refused replacement, want the round still open", role, c.UpdateRound)
		}
	}
	rig.rt.FailReplacePod(nil)
	rig.awaitReplacement(2, "once the runtime takes the replacement")
	for _, role := range landedRoles {
		rig.awaitClaim(role, "its round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	if reads := rig.workspaceReads(); reads != 2 {
		t.Fatalf("the workspace was read %d times, want twice: once before each replacement asked for", reads)
	}
	rig.wantToldOnce("once the runtime took the replacement")
}
