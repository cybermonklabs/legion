package workflowcore_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A loaded task's own pull request state is "" (the record holds no pull request of the task), open,
// merged or closed, whatever GitHub wrote: the copy's premise on every GitHub write. GitHub's draft
// flag is a column of its own (record.Store.SetPullRequestDraft), so a draft loads open. The record
// refuses any other state, "" and draft among them, with pull_requests' own check (SQLSTATE 23514),
// on a new row and over an open one, and the task then loads as it stood. Task m, the plan's task
// that merges, stands at its merge on the issue's own branch, where its pull request is #42.
func TestPremiseATasksLoadedPullStateIsOneOfFour(t *testing.T) {
	t.Parallel()
	pair := []string{"implementer", "reviewer"}
	atMerge := func(r *rig) {
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			return putContractPlan(ctx, tx, false, contractTask{id: "m", roles: pair})
		})
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			return standTask(ctx, tx, "m", contractMerge, record.TaskRunning)
		})
	}
	pullState := func(r *rig) string {
		r.t.Helper()
		s := r.load(workflow.Event{})
		if len(s.Tasks) != 1 || s.Tasks[0].ID != "m" || s.Tasks[0].At != 4 {
			r.t.Fatalf("the plan loads the tasks %+v, want task m alone at its merge, place 4: this case proves nothing", s.Tasks)
		}
		return s.Tasks[0].PullState
	}
	for _, tc := range []struct {
		name  string
		pr    *record.PullRequest
		draft bool
		want  string
	}{
		{name: "no pull request of its own", want: ""},
		{name: "open", pr: &record.PullRequest{State: record.PullRequestOpen, HeadSHA: "h1"}, want: "open"},
		{name: "open, a draft on GitHub", pr: &record.PullRequest{State: record.PullRequestOpen, HeadSHA: "h1"}, draft: true, want: "open"},
		{name: "merged", pr: &record.PullRequest{State: record.PullRequestMerged, HeadSHA: "h1", MergeSHA: "m1"}, want: "merged"},
		{name: "closed", pr: &record.PullRequest{State: record.PullRequestClosed, HeadSHA: "h1"}, want: "closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted, nil)
			atMerge(r)
			if tc.pr != nil {
				r.seedPullRequest(*tc.pr)
			}
			if tc.draft {
				r.write(func(ctx context.Context, tx pgx.Tx) error {
					changed, err := record.NewStore().SetPullRequestDraft(ctx, tx, "sjawhar/legion", 42, true, epoch, epoch)
					if err == nil && !changed {
						r.t.Fatal("GitHub's draft flag was not written: this case proves nothing")
					}
					return err
				})
			}
			if got := pullState(r); got != tc.want {
				t.Fatalf("task m's pull request state loads as %q, want %q", got, tc.want)
			}
		})
	}
	for _, bad := range []record.PullRequestState{"draft", ""} {
		t.Run(fmt.Sprintf("the record refuses the state %q", bad), func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted, nil)
			atMerge(r)
			refused := func(pr record.PullRequest) {
				r.t.Helper()
				pr.Issue, pr.Repo, pr.Branch, pr.Generation, pr.Failing, pr.State = issueKey, "sjawhar/legion", claim.IssueBranch(issueKey), 7, []string{}, bad
				tx, err := r.pool.Begin(r.t.Context())
				if err != nil {
					r.t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				err = record.NewStore().PutPullRequest(r.t.Context(), tx, pr)
				if err == nil || !strings.Contains(err.Error(), "pull_requests_state_check") || !strings.Contains(err.Error(), "23514") {
					r.t.Fatalf("the write of #%d in the state %q answered %v, want pull_requests_state_check to refuse it (SQLSTATE 23514)", pr.Number, bad, err)
				}
			}
			refused(record.PullRequest{Number: 42, HeadSHA: "h1"})
			if got := pullState(r); got != "" {
				t.Fatalf("after the refused write task m's pull request state loads as %q, want none", got)
			}
			r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "h1"})
			refused(record.PullRequest{Number: 42, HeadSHA: "h2"})
			if got := pullState(r); got != "open" {
				t.Fatalf("after the refused write over its open pull request task m's pull request state loads as %q, want open", got)
			}
		})
	}
}
