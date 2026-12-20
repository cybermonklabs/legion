package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheLoaderReadsWhetherTheBaseHoldsThePassedHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		passed string
		want   bool
	}{
		{name: "the base holds the passed head", passed: "h1", want: true},
		{name: "control: the base was read to hold an older passed head", passed: "h2", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Testing, nil)
			r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: tc.passed})
			r.carry("passed-h1", func(s *workflow.State) { s.Tasks[0].PassedHead = "h1" })
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				// The pre-migration control needs the storage column without the new loader.
				if _, err := tx.Exec(ctx, `alter table plan_tasks add column if not exists passed_head_on_base text not null default ''`); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `update plan_tasks set passed_head_on_base = 'h1' where issue = $1 and generation = 7 and task = 'default'`, issueKey)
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
