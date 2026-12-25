package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func startTaskNow(ctx context.Context, tx pgx.Tx, records record.Store, key string, start record.SuperviseRequest) (string, error) {
	if start.Awaiting == nil {
		return start.Task, nil
	}
	return workflow.ResumeAwaitedRootTask(ctx, tx, records, key, *start.Awaiting)
}

func (r *mainPathRig) prompted() string {
	r.t.Helper()
	prompts := r.prompts()
	if len(prompts) != 1 {
		r.t.Fatalf("the architect was prompted %d times (%+v), want the one resume", len(prompts), prompts)
	}
	return prompts[0].Message
}

func mustName(t *testing.T, what, text string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Fatalf("%s %q, want it to name %q", what, text, w)
		}
	}
}

func mustNotName(t *testing.T, what, text string, not ...string) {
	t.Helper()
	for _, n := range not {
		if strings.Contains(text, n) {
			t.Fatalf("%s %q, want no %q", what, text, n)
		}
	}
}

func TestAHeldTaskWithNoResumeMarkIsSentAsItsText(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	root := r.waitingRoot()
	root.Status = "in_progress"
	r.put(root)
	r.launchArchitect()
	const text = "Your primary document is not approved at version 13. Continue."
	if err := r.machine().Handle(r.ctx, supervise.RequestDeliver{Claim: r.token, Task: text, Generation: 1, ID: "outbox:7", Row: 7}); err != nil {
		t.Fatalf("queue the earlier release's task: %v", err)
	}
	r.waitMachine()
	if got := r.prompted(); got != text {
		t.Fatalf("the earlier release's held task was sent as %q, want its own text %q", got, text)
	}
	var marked bool
	if err := r.pool.QueryRow(context.Background(), `select resume is not null from pending_task_deliveries where claim_token = $1`, string(r.token)).Scan(&marked); err != nil || marked {
		t.Fatalf("the stored delivery carries a resume mark = %t (%v), want none", marked, err)
	}
}
