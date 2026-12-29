package daemon

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func launchOverAFailedRoundCall(t *testing.T) (*podUpdateRig, runtime.TakenPod) {
	t.Helper()
	rig := podlessBreakingRound(t)
	rig.rt.FailReplaceIssuePod(context.DeadlineExceeded)
	rig.tick()
	if asked := rig.byIssueAsks(); len(asked) != 1 {
		t.Fatalf("the replacement by issue was asked %+v, want once", asked)
	}
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("the store holds %d records once the round's call failed, want the round's", records)
	}
	rig.rt.FailReplaceIssuePod(nil)

	taken := movedFacetTaken(rig, "launch-pod-1", runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{launchReadCommit}, Count: 1}, nil)
	if err := rig.s.recordLaunchTakes(rig.ctx, taken); err != nil {
		t.Fatalf("record the launch's act: %v", err)
	}
	rig.rt.ScriptIssuePod(podUpdateIssue, "")
	return rig, taken
}

func wantRoundEndedAsTheLaunchsAct(t *testing.T, rig *podUpdateRig) {
	t.Helper()
	rig.awaitSwept(claim.RoleImplementer, "its round to end as the launch's act", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	for range roundSweeps {
		rig.tick()
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written %q, want nothing: the launch's act took the round's pod, and its notice is the one word of the act", messages)
	}
	if told := rig.architectNotices(record.WorkspaceTakenNotice); len(told) != 1 {
		t.Fatalf("the architect was told %+v, want one workspace-taken notice, the launch's", told)
	}
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d records once the notice is queued, want none", records)
	}
}

func TestALaunchsFinishThatTakesARoundsRecordEndsThatRound(t *testing.T) {
	t.Parallel()
	rig, taken := launchOverAFailedRoundCall(t)
	rig.s.tellLaunchTook(rig.ctx, taken)
	wantRoundEndedAsTheLaunchsAct(t, rig)
}

func TestALaunchsFinishEndsTheRoundItTookWhereTheStoreCannotReadTheClaims(t *testing.T) {
	t.Parallel()
	rig, taken := launchOverAFailedRoundCall(t)
	token := rig.tokens[claim.RoleImplementer]
	var outcomes string
	if err := rig.pool.QueryRow(rig.ctx, `select turn_outcomes::text from claims where token = $1`, string(token)).Scan(&outcomes); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(rig.ctx, `update claims set turn_outcomes = '{"unreadable": true}'::jsonb where token = $1`, string(token)); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.s.supervisor.EveryClaimOfProject(rig.ctx); err == nil {
		t.Fatal("the store read the project's claims over the unreadable row, so this case proves nothing")
	}
	rig.s.tellLaunchTook(rig.ctx, taken)
	if _, err := rig.pool.Exec(rig.ctx, `update claims set turn_outcomes = $2::jsonb where token = $1`, string(token), outcomes); err != nil {
		t.Fatal(err)
	}
	wantRoundEndedAsTheLaunchsAct(t, rig)
}
