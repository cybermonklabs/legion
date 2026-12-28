package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestFlowVerificationResumeOpensNewRun(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	ctx := t.Context()
	var old int64
	if err := rig.pool.QueryRow(ctx, `insert into flow_runs (project, issue, began_at, began_by)
		values ('LEGION', $1, $2, 'admission') returning id`, waitChild, rig.now.Add(-time.Hour)).Scan(&old); err != nil {
		t.Fatalf("seed the previously started verification run: %v", err)
	}
	rig.mergeChild()
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
	move := func(status string, seq int64) {
		rig.fact(intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: status, Title: waitChild,
			Parent: waitRoot, Rank: "V", DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: seq})
	}
	move("backlog", 2)
	rig.stands(waitChild, phase.Verifying, "backlog")
	var ended bool
	if err := rig.pool.QueryRow(ctx, `select ended_at is not null from flow_runs where id=$1`, old).Scan(&ended); err != nil || !ended {
		t.Fatalf("parked verification's run: got ended=%v (%v), want ended=true", ended, err)
	}
	move("todo", 3)
	rig.stands(waitChild, phase.Verifying, "testing")
	var restarted int64
	var beganBy string
	if err := rig.pool.QueryRow(ctx, `select id, began_by from flow_runs where project='LEGION' and issue=$1 and ended_at is null`,
		waitChild).Scan(&restarted, &beganBy); err != nil || restarted == old || beganBy != "resume" {
		t.Fatalf("resumed verification's in-flight run: got (%d, %q), %v; want (new identity distinct from %d, resume)", restarted, beganBy, err, old)
	}
}
