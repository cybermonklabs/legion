package workflowcore_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func (r *rig) openRunClaim(role string) string {
	r.t.Helper()
	var token string
	if err := r.pool.QueryRow(r.t.Context(), `select claim from step_starts where issue = $1 and role = $2 and run = 'open' and entry = 0`,
		issueKey, role).Scan(&token); err != nil {
		r.t.Fatalf("read the open run of %s raised by no start: %v", role, err)
	}
	return token
}

func TestAReportIsReadOnItsClaimsRunWhatEverItsEntry(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing)
	token := r.openRunClaim("implementer")
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c2"})
	report := workflow.Report{Key: "handoff:LEGION-208:7:7:7:implementer:implementing::5:c2:", Claim: token, Role: "implementer",
		Generation: 7, Serving: 7, Entry: 5, Commit: "c2", Body: `{"head":"c2"}`, Record: "rec-implement",
		Version: 1, Session: "ses-implementer"}
	got := r.apply(report.Key, workflow.NewReport(0, report))
	if answer := workflowcore.AnswerOf(got); answer != (workflowcore.Answer{}) || !got.Spent {
		t.Fatalf("the implementer's report was answered %+v (effects %+v), want it taken", answer, got.Effects)
	}
	if n := r.count(`select count(*) from retained_phases where issue = $1 and role = 'implementer' and handoff_commit = 'c2' and step_task = 'default'`,
		issueKey); n != 1 {
		t.Fatalf("implementer rows of task default at c2 = %d, want the report's one", n)
	}
}

func TestTheOwnersAcceptanceLoadsItsRunWithNoEntry(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Accepting)
	token := r.openRunClaim("architect")
	s := r.load(workflow.NewSettle(0))
	if len(s.Tasks) != 1 || s.Tasks[0].At != 5 || s.Tasks[0].Line[4].Phase != workflow.Accepting {
		t.Fatalf("the issue loads the tasks %+v, want its one task at the owner's acceptance, place 5: this case proves nothing", s.Tasks)
	}
	var at []workflow.Run
	for _, run := range s.Runs {
		if run.Task == "default" && run.Place == 5 {
			at = append(at, run)
		}
	}
	if len(at) != 1 || at[0].Claim != token || at[0].Entry != 0 || at[0].Given {
		t.Fatalf("the load gives the runs %+v at the owner's acceptance, want its one run under %s with no entry, not given", at, token)
	}
}
