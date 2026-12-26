package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAFreshReviewerCanLaunchForThePinnedInputWithoutAPullRequest(t *testing.T) {
	t.Parallel()
	const key = "CAPTURE-1"
	const head = "1111111111111111111111111111111111111111"
	for _, tc := range []struct {
		name   string
		needs  []string
		sink   bool
		writer bool
		want   error
	}{
		{name: "one input", needs: []string{"a"}},
		{name: "merging", needs: []string{"a"}, sink: true, want: supervise.ErrNoReviewPullRequest},
		{name: "several inputs", needs: []string{"a", "b"}, want: supervise.ErrNoReviewPullRequest},
		{name: "implementation", needs: []string{"a"}, writer: true, want: supervise.ErrNoReviewPullRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: key, Tree: key, Project: "CAPTURE", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
				Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"}
			putOutboxIssue(t, pool, records, issue)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				owner, err := claim.NewToken("capture", key, claim.RoleArchitect)
				if err != nil {
					return err
				}
				version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner,
					ArtifactID: "plan-artifact", GivenBy: owner, GivenAt: time.Now().UTC()}
				var tasks []record.PlanTask
				inputs := make(map[string]string, len(tc.needs))
				for _, id := range tc.needs {
					tasks = append(tasks, record.PlanTask{Task: id, State: record.TaskPassed})
					inputs[id] = head
				}
				place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
				var steps []record.PlanStep
				if tc.writer {
					steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "review", Position: 1,
						Role: string(claim.RoleImplementer), Type: planwords.TypeImplementation})
					place.Position++
				}
				steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "review", Position: place.Position,
					Role: string(claim.RoleReviewer), Type: planwords.TypeReview})
				tasks = append(tasks, record.PlanTask{Task: "review", Needs: tc.needs, State: record.TaskRunning, Place: place})
				if !tc.sink {
					tasks = append(tasks, record.PlanTask{Task: "ship", Needs: []string{"review"}, State: record.TaskWaiting})
				}
				for i := range tasks {
					tasks[i].Issue, tasks[i].Generation, tasks[i].PlanVersion = key, 1, 1
				}
				if err := records.PutPlan(ctx, tx, version, tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
					return err
				}
				if err := records.SetJoinedHeads(ctx, tx, key, 1, "review", "", inputs); err != nil {
					return err
				}
				if _, ran, err := records.RunOfClaim(ctx, tx, key, 1, captureReviewClaim); err != nil || ran {
					return fmt.Errorf("read the fresh reviewer's run (found %t): %v", ran, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			w := readRuntime(pool, "", quietLogger())
			head, base, err := w.reviewCommits(ctx, key, claim.RoleReviewer, captureReviewClaim, time.Time{})
			if !errors.Is(err, tc.want) || head != "" || base != "" {
				t.Fatalf("the fresh reviewer's commits = %q..%q, %v, want no pull request range and error %v", base, head, err, tc.want)
			}
		})
	}
}
