package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func sameRoleNoticeRun(ctx context.Context, tx pgx.Tx, records record.Store, task record.TaskID, place record.TaskPlace,
	role claim.Role, token claim.Token, entry int64, pr *record.PullRequest,
) (record.Run, error) {
	return records.StartRun(ctx, tx, task, place, record.RunStart{
		Claim: token, StartedAt: stepClock, Entry: record.RunEntry{Entry: entry, Task: "Work on " + task.String() + "."},
		PullRequest: pr, PullRequestRead: true,
		Record: func(ref record.StepRef) record.StepRecord {
			return record.StepRecord{ID: StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()), Task: task.String(),
				Step: ref.Position(), Kind: ref.Kind(), Role: string(role), Agent: string(token), Generation: ref.Generation(), StartedAt: &stepClock}
		},
	})
}

func otherPullPremises(t *testing.T, tx pgx.Tx, m mergingIssue, child record.Issue, pr record.PullRequest, merge record.Run) {
	t.Helper()
	row, err := m.engine.store.PullRequestRowByNumber(t.Context(), tx, pr.Repo, pr.Number)
	if err != nil {
		t.Fatal(err)
	}
	if row == nil || row.Issue != child.Key || !row.Linked || row.State != record.PullRequestOpen || row.HeadSHA != m.b.HeadSHA {
		t.Fatalf("premise: the row of #%d = %+v; want %s's, linked, open at #%d's head %s", pr.Number, row, child.Key, m.b.Number, m.b.HeadSHA)
	}
	stored, err := m.engine.store.Plan(t.Context(), tx, child.Key, child.Generation)
	if err != nil || stored == nil {
		t.Fatalf("premise: the plan of %s at generation %d = %v, %v", child.Key, child.Generation, stored, err)
	}
	if task, ok := stored.TaskOfBranch(child, row.Repo, row.Branch); !ok || task != "a" {
		t.Fatalf("premise: #%d's branch %s is task %q's (%t); want task a's", pr.Number, row.Branch, task, ok)
	}
	runs, err := m.engine.store.OpenRuns(t.Context(), tx, []string{child.Key})
	if err != nil {
		t.Fatal(err)
	}
	var merges []record.StepRef
	for _, open := range runs {
		if open.Ref.Kind() == record.PlaceMerge {
			merges = append(merges, open.Ref)
		}
	}
	if len(merges) != 1 || merges[0] != merge.Ref || merge.Ref.Task().String() != "b" {
		t.Fatalf("premise: the open merge runs of %s = %+v; want task b's run %+v alone", child.Key, merges, merge.Ref)
	}
}
