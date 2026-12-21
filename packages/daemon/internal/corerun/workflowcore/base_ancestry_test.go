package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The loader reads the task's work as on main (PassedHeadOnMain) where the record holds the answer
// of a read that its base holds its passed head, while that answer is of its passed head, of its
// repository, and of its base now: the base its own pull request records, else the plan's. The
// controls are the answer of an older passed head, the answer of main once the pull request records
// another base (a retarget), and an answer of another repository.
//
// The fault it catches is an answer counted by its head alone, so work a retarget took off the base
// that holds it still loads as on main.
func TestTheLoaderReadsWhetherTheBaseHoldsThePassedHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		passed string
		// base is the base the pull request records, "" for none; repo the repository the answer is of.
		base, repo string
		want       bool
	}{
		{name: "the base holds the passed head", passed: "h1", repo: "sjawhar/legion", want: true},
		{name: "the base the pull request records holds the passed head", passed: "h1", base: "main", repo: "SJawhar/Legion", want: true},
		{name: "control: the base was read to hold an older passed head", passed: "h2", repo: "sjawhar/legion"},
		{name: "control: the pull request moved to another base", passed: "h1", base: "release", repo: "sjawhar/legion"},
		{name: "control: the answer is of another repository", passed: "h1", repo: "acme/widgets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Testing, nil)
			r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: tc.passed, Base: tc.base})
			r.carry("passed-h1", func(s *workflow.State) { s.Tasks[0].PassedHead = "h1" })
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update plan_tasks set passed_head_on_base = 'h1', passed_head_on_base_repo = $2,
					passed_head_on_base_branch = 'main', passed_head_on_base_tip = 'main-1'
					where issue = $1 and generation = 7 and task = 'default'`, issueKey, tc.repo)
				return err
			})
			if tc.passed != "h1" {
				r.carry("passed-"+tc.passed, func(s *workflow.State) { s.Tasks[0].PassedHead = tc.passed })
			}
			task := r.load(workflow.Event{}).Tasks[0]
			if task.PassedHead != tc.passed || task.PullState != workflow.PullRequestOpen || task.PassedHeadOnMain != tc.want {
				t.Fatalf("the task loads passed head %q, its pull request %s, PassedHeadOnMain %t; want %q, open, %t",
					task.PassedHead, task.PullState, task.PassedHeadOnMain, tc.passed, tc.want)
			}
		})
	}
}

func TestANewPassedHeadQueuesTheBasesReadOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	reads := func() int {
		return r.count(`select count(*) from outbox where issue = $1 and kind = $2 and payload = '{"generation": 7}'::jsonb`,
			issueKey, "base_ancestry_read")
	}
	r.carry("no-head", func(s *workflow.State) { s.Tasks[0].Pass = 1 })
	if n := reads(); n != 0 {
		t.Fatalf("a step that wrote no passed head queued %d reads of the base, want none", n)
	}
	r.carry("passed-h1", func(s *workflow.State) { s.Tasks[0].PassedHead = "h1" })
	if n := reads(); n != 1 {
		t.Fatalf("the pass at h1 queued %d reads of the base, want one", n)
	}
	r.carry("passed-h2", func(s *workflow.State) { s.Tasks[0].PassedHead = "h2" })
	if n := reads(); n != 1 {
		t.Fatalf("the pass at h2 while the read of h1 waits leaves %d reads of the base, want the one", n)
	}
}
