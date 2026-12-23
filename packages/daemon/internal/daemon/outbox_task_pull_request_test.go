package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestLinkedMergeTakesTheMergeOfATaskWithoutItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		withOwn    bool
		lateOwn    bool
		duringBoot bool
		want       phase.Phase
	}{
		{name: "nothing ahead of base", want: phase.Verifying},
		{name: "linked merge during boot", duringBoot: true, want: phase.Verifying},
		{name: "own pull request still open", withOwn: true, want: phase.Merging},
		{name: "own pull request recorded after the merge run ends", withOwn: true, lateOwn: true, want: phase.Merging},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const input, sink = "input", "sink"
			rig := newTaskBranchRig(t, plannedTask{id: input}, plannedTask{id: sink, needs: []string{input}, stepType: stepplan.TypeReview})
			issue := taskBranchIssue
			ctx := t.Context()
			if tc.withOwn {
				rig.github.Commit(t, rig.branch(t, input), map[string]string{"work.txt": "work\n"}, "work")
			} else {
				fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+rig.branch(t, input), rig.github.Head(t, "main"))
			}
			inputTask := rig.task(t, input)
			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				return rig.records.MoveTask(ctx, tx, inputTask.ID, inputTask.Place, record.TaskDone)
			}); err != nil {
				t.Fatal(err)
			}

			branch := rig.branch(t, sink)
			head := rig.github.Head(t, rig.branch(t, input))
			fixturegit.Isolated(t, t.TempDir()).Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+branch, head)
			var ownNumber int
			if tc.withOwn {
				// The preparation agent, not the daemon, supplies the task's own pull request.
				agent := githubrest.Client{Token: "preparation-agent", API: githubrest.RepositoryAPI(rig.runner.githubAPI, ghrepo.MustParse(issue.Repo))}
				var pull githubrest.PullRequest
				if err := agent.Post(ctx, "/pulls", map[string]string{"title": fmt.Sprintf("%s: %s", issue.Key, sink),
					"head": branch, "base": "main", "body": "Dispatch: " + issue.Key}, &pull); err != nil || pull.Number == 0 {
					t.Fatalf("open the agent's pull request: %+v, %v", pull, err)
				}
				ownNumber = pull.Number
			}
			const linkedNumber = 42
			task := rig.task(t, sink)
			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				var own record.PullRequest
				if tc.withOwn {
					own = record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: ownNumber,
						Branch: branch, Base: "main", HeadSHA: head, State: record.PullRequestOpen}
					if !tc.lateOwn {
						if err := rig.records.PutPullRequest(ctx, tx, own); err != nil {
							return err
						}
					}
				}
				if err := rig.records.ReplacePullRequestLinks(ctx, tx, issue.Key, []record.PullRequestLink{{Repo: issue.Repo, Number: linkedNumber}}); err != nil {
					return err
				}
				if err := rig.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: linkedNumber,
					Branch: "fix/linked", Base: "main", HeadSHA: "linked-head", State: record.PullRequestOpen}); err != nil {
					return err
				}
				place := record.TaskPlace{Kind: record.PlaceMerge}
				if err := rig.records.MoveTask(ctx, tx, task.ID, place, record.TaskRunning); err != nil {
					return err
				}
				token, err := claim.NewToken("legion", issue.Key, claim.RoleMerger)
				if err != nil {
					return err
				}
				run, err := rig.records.StartRun(ctx, tx, task.ID, place, record.RunStart{
					Claim: token, StartedAt: time.Now(),
					PullRequestRead: tc.lateOwn,
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()),
							Task: sink, Kind: place.Kind, Role: string(claim.RoleMerger), Agent: string(token), Generation: issue.Generation}
					},
				})
				if err != nil {
					return err
				}
				if tc.lateOwn {
					// Recording a pull request binds open runs but leaves the selection of an ended run intact.
					if _, _, err := rig.records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
					if err := rig.records.PutPullRequest(ctx, tx, own); err != nil {
						return err
					}
				}
				issue.Status = "retro"
				_, err = seedIssueAt(ctx, tx, rig.records, issue, phase.Merging)
				if err != nil {
					return err
				}
				runPull, err := rig.records.MergeRunPullRequestRow(ctx, tx, issue.Key)
				if wantOwn := tc.withOwn && !tc.lateOwn; err == nil && (runPull != nil) != wantOwn {
					t.Fatalf("the merge run names %+v, want an own pull request: %t", runPull, wantOwn)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}

			if tc.duringBoot {
				rig.runner.handlers[0].(*workflow.Engine).AwaitBoot("daemon", "boot")
			}
			result, err := intake.ApplyFact(ctx, rig.pool, "github", "linked-merge", intake.PullRequestMerged{
				Repo: issue.Repo, Number: linkedNumber, Base: "main", HeadSHA: "linked-head", MergeSHA: "linked-merge", MergedAt: time.Now(),
			}, rig.runner.handlers...)
			if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
				t.Fatalf("deliver the linked merge: result %+v, error %v", result, err)
			}

			if tc.duringBoot {
				if got := rig.task(t, sink); got.State != record.TaskRunning {
					t.Fatalf("before the boot fact: task state = %s, want running", got.State)
				}
				result, err := intake.ApplyFact(ctx, rig.pool, "daemon", "boot", intake.DaemonBooted{Boot: 1}, rig.runner.handlers...)
				if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
					t.Fatalf("apply the boot fact: result %+v, error %v", result, err)
				}
			}

			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := rig.records.PullRequestRowByNumber(ctx, tx, issue.Repo, linkedNumber)
				if err != nil {
					return err
				}
				if pr == nil || !pr.Linked || pr.State != record.PullRequestMerged || pr.MergedAsOwn {
					t.Fatalf("recorded pull request = %+v, want a merged link, not the task's own pull request", pr)
				}
				got, err := rig.records.Issue(ctx, tx, issue.Key)
				if err != nil {
					return err
				}
				if got == nil {
					t.Fatal("the linked merge left no issue record")
				}
				if got.Phase != tc.want {
					t.Fatalf("after the linked merge: phase = %s, want %s", got.Phase, tc.want)
				}
				if !tc.withOwn && (got.Merge.Number != linkedNumber || got.Merge.SHA != "linked-merge") {
					t.Fatalf("merge snapshot = %+v, want the linked merge", got.Merge)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			wantTask := record.TaskDone
			if tc.withOwn {
				wantTask = record.TaskRunning
			}
			if got := rig.task(t, sink); got.State != wantTask {
				t.Fatalf("merging task state = %s, want %s", got.State, wantTask)
			}
		})
	}
}
