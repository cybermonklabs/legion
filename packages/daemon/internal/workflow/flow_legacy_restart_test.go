package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestFlowLegacyVerificationResumeOpensNewRun(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	ctx := t.Context()
	if _, err := rig.pool.Exec(ctx, `insert into flow_runs (project, issue, began_at, began_by)
		values ('LEGION', $1, $2, 'admission')`, waitRoot, rig.now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	rig.mergeChild()
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
	rig.fact(intake.DaemonBooted{Boot: 1})
	wantUnseeded := func(want bool) {
		t.Helper()
		var got bool
		if err := rig.pool.QueryRow(ctx, `select exists (select 1 from flow_unseeded where project='LEGION')`).Scan(&got); err != nil || got != want {
			t.Fatalf("pre-record verification leaves any unseeded run: got %v (%v), want %v", got, err, want)
		}
	}
	wantUnseeded(true)
	move := func(status string, seq int64) {
		rig.fact(intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: status, Title: waitChild,
			Parent: waitRoot, Rank: "V", DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: seq})
	}
	move("backlog", 2)
	rig.stands(waitChild, phase.Verifying, "backlog")
	wantUnseeded(false)
	move("todo", 3)
	rig.stands(waitChild, phase.Verifying, "testing")
	var id int64
	var by string
	if err := rig.pool.QueryRow(ctx, `select id, began_by from flow_runs where project='LEGION' and issue=$1 and ended_at is null`,
		waitChild).Scan(&id, &by); err != nil || id <= 0 || by != "resume" {
		t.Fatalf("pre-record verification resumed: got (%d, %q) (%v), want a new in-flight identity from resume", id, by, err)
	}
	wantUnseeded(false)
}
