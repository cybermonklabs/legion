package daemon

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestABootQueuesAReadOfTheReportOfEachGivenLaunch(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	r.o.holdOutbox = func(row record.OutboxRow) bool { return row.Kind == record.OutboxKindReportRead }
	issue := r.issue(1)
	c := r.running(issue, claim.RoleImplementer, supervise.StateWorking)
	r.seed(r.root(issue, phase.Implementing), c)
	r.board.showWorkflow(issue, dispatch.WorkflowSnapshot{Issue: issue, Project: r.cfg.Project, Revision: 1, Open: true, Labeled: true,
		Status: "in_progress", Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan: &dispatch.WorkflowPlan{ID: "positional", Generation: 1, Source: "default", Tasks: []dispatch.WorkflowTask{{ID: "default"}}}})
	run := seedEntryRun(t, r.pool, issue, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Implement the plan."}, time.Time{})
	launch := reportLaunch(c, run)
	launch.TaskContext = []byte(`{"phase":"implementing"}`)
	giveReportLaunch(t, r.pool, launch)
	r.boot()
	reads := r.count(`select count(*) from outbox where kind = $1 and issue = $2 and payload->>'run' = $3
		and coalesce((payload->>'launch')::bigint, 0) = $4 and coalesce(payload->>'receipt', '') = ''
		and not coalesce((payload->>'cancel')::boolean, false)`,
		string(record.OutboxKindReportRead), issue, run.Kept.ID, int64(launch.Launch))
	if reads != 1 {
		t.Fatalf("after boot the outbox holds %d reads of run %s's report for launch %d with no receipt, want one; outbox: %v",
			reads, run.Kept.ID, launch.Launch, r.outboxRows(issue))
	}
}
