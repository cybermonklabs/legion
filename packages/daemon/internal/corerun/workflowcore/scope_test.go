package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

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
	if n := r.count(`select count(*) from phases where issue = $1 and role = 'implementer' and handoff_commit = 'c2' and step_task = 'default'`,
		issueKey); n != 1 {
		t.Fatalf("implementer rows of task default at c2 = %d, want the report's one", n)
	}
}

func TestAnIssueWithNoPlanRowsIsItsOneTask(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Implementing)
	token := r.openRunClaim("implementer")
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c1"})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		for _, table := range []string{"plan_steps", "plan_tasks", "issue_plans"} {
			if _, err := tx.Exec(ctx, `delete from `+table+` where issue = $1`, issueKey); err != nil {
				return err
			}
		}
		return nil
	})
	report := workflow.Report{Key: "handoff:LEGION-208:7:7:7:implementer:implementing::0:c2:", Claim: token, Role: "implementer",
		Generation: 7, Serving: 7, Commit: "c2", Body: `{"head":"c2"}`, Record: "rec-implement",
		Version: 1, Session: "ses-implementer", GitHubUnread: true}
	s := r.load(workflow.NewReport(0, report))
	if len(s.Tasks) != 1 || s.Tasks[0].ID != "" || len(s.Tasks[0].Line) != len(phase.Order) || s.Tasks[0].At != 2 {
		t.Fatalf("the issue with no plan rows loads the tasks %+v, want its one task \"\" on today's line at implementing, place 2", s.Tasks)
	}
	if want := (workflow.Run{Task: "", Place: 2, Role: "implementer", Claim: token}); len(s.Runs) != 1 || s.Runs[0].Task != want.Task ||
		s.Runs[0].Place != want.Place || s.Runs[0].Role != want.Role || s.Runs[0].Claim != want.Claim {
		t.Fatalf("the issue with no plan rows loads the runs %+v, want the implementer's open run at place 2 of task \"\"", s.Runs)
	}
	got := r.apply(report.Key, workflow.NewReport(0, report))
	if answer := workflowcore.AnswerOf(got); answer != (workflowcore.Answer{}) || !got.Spent {
		t.Fatalf("the implementer's report was answered %+v (effects %+v), want it taken", answer, got.Effects)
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
