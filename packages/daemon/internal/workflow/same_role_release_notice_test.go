package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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

func TestConflictRowsStayWithTheirOwnSameRoleRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stale string
		role  claim.Role
		at    phase.Phase
	}{
		{"a", conflictChecker, phase.Step},
		{"b", conflictChecker, phase.Step},
		{"a", claim.RoleReviewer, phase.Reviewing},
		{"b", claim.RoleReviewer, phase.Reviewing},
	} {
		t.Run(string(tc.at)+"/cancelled "+tc.stale, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			issue, stale := stepRoot(t, pool, tc.at), tc.stale
			seedTasks(t, pool, issue.Key, issue.Generation,
				planTask{id: "a", steps: []string{"implementer", string(tc.role)}, agents: []claim.Agent{"implementer", "check-a"}, state: record.TaskRunning, place: stepPlace(2)},
				planTask{id: "b", steps: []string{"implementer", string(tc.role)}, agents: []claim.Agent{"implementer-2", "check-b"}, state: record.TaskRunning, place: stepPlace(2)})
			pulls, tokens, runs := map[string]*record.PullRequest{}, map[string]claim.Token{}, map[string]record.Run{}
			for i, task := range []string{"a", "b"} {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					ctx, records := t.Context(), engine.store
					id := storedTaskID(t, tx, records, issue.Key, issue.Generation, task)
					branch, err := records.AssignTaskBranch(ctx, tx, id)
					if err != nil {
						return err
					}
					token, err := claim.AgentToken("legion", issue.Key, claim.Agent("check-"+task))
					if err != nil {
						return err
					}
					pr := &record.PullRequest{Issue: issue.Key, Repo: issue.GitHubRepo, Number: 42 + i, Branch: branch, Base: "main",
						State: record.PullRequestOpen, HeadSHA: "head-" + task, ConflictingHead: "head-" + task, Failing: []string{}}
					if err := records.PutPullRequest(ctx, tx, *pr); err != nil {
						return err
					}
					run, err := sameRoleNoticeRun(ctx, tx, records, id, stepPlace(2), tc.role, token, int64(3+i), pr)
					pulls[task], tokens[task], runs[task] = pr, token, run
					return err
				})
			}
			for _, task := range []string{"a", "b"} {
				onTask(t, pool, engine, issue.Key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					return engine.tellConfirmedConflict(ctx, tx, s, pulls[task])
				})
			}
			before := conflictNoticeRowsDeliver(t, pool, engine)
			if len(before) != 2 || !before[string(tokens["a"])] || !before[string(tokens["b"])] {
				t.Fatalf("queued conflicts before cancellation = %v; want one deliverable row for each claim %v", before, tokens)
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx, run := t.Context(), runs[stale]
				if _, _, err := engine.store.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
				return engine.store.StopTask(ctx, tx, run.Ref.Task(), "cancelled with a notice still queued")
			})
			live := "b"
			if stale == "b" {
				live = "a"
			}
			if got := conflictNoticeRowsDeliver(t, pool, engine); len(got) != 2 || got[string(tokens[stale])] || !got[string(tokens[live])] {
				t.Errorf("conflict deliveries after %s stopped = %v; want only %s's notice deliverable to %s", stale, got, live, tokens[live])
			}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				pr := pulls[stale]
				_, got, err := ConflictNoticeAt(ctx, engine.store, tx, issue.Key, record.ConflictDelivery{Generation: issue.Generation,
					Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA, Phase: tc.at}, tokens[live])
				if got != nil {
					t.Errorf("%s can receive cancelled %s's pull request #%d", tokens[live], stale, pr.Number)
				}
				return err
			})
			if tc.at == phase.Reviewing {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					ctx, run := t.Context(), runs[live]
					if _, _, err := engine.store.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
					_, err := sameRoleNoticeRun(ctx, tx, engine.store, run.Ref.Task(), stepPlace(2), tc.role, tokens[stale], 7, pulls[live])
					return err
				})
				newHead := *pulls[live]
				newHead.HeadSHA, newHead.ConflictingHead, newHead.ConflictNotice = "replacement-"+live, "replacement-"+live, nil
				seedPR(t, pool, newHead)
				onTask(t, pool, engine, issue.Key, live, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					return engine.tellConfirmedConflict(ctx, tx, s, &newHead)
				})
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					for _, pr := range []*record.PullRequest{pulls[stale], &newHead} {
						_, got, err := ConflictNoticeAt(ctx, engine.store, tx, issue.Key, record.ConflictDelivery{Generation: issue.Generation,
							Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA, Phase: tc.at}, tokens[stale])
						if err != nil {
							return err
						}
						if (got != nil) != (pr.Number == newHead.Number) {
							t.Errorf("reused claim %s received %v for #%d; want only live #%d", tokens[stale], got, pr.Number, newHead.Number)
						}
					}
					return nil
				})
			}
		})
	}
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
