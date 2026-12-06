package daemon

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// startAtRefusedClaim and startAtRefusedTask are the implementer of LEGION-208 and its task of the
// next change, written before the change's start at the branch ran, whose start the shim refused.
var (
	startAtRefusedClaim = supervise.Claim{Token: "legion-LEGION-208-implementer", Issue: "LEGION-208", Role: claim.RoleImplementer}
	startAtRefusedTask  = supervise.Delivery{ID: "outbox:7", Phase: phase.Implementing, Generation: 3, Entry: 2,
		StartAt: supervise.StartAt{StartAt: runtime.StartAt{Bookmark: "legion/LEGION-208", Base: "main"}}}
)

const startAtRefusal = "Bookmark legion/LEGION-208 is conflicted. The working copy did not move."

// The owning architect's notice of a start the shim refused (supervise's Deps.StartAtRefused) is a
// row the outbox takes, of the kind an architect reads for a next change's workspace, and carries
// the shim's words in quotes, so no line of them leaves the field.
func TestAStartAtBranchRefusalIsANoticeTheOutboxTakes(t *testing.T) {
	t.Parallel()
	notice := StartAtRefusedNotice(startAtRefusedClaim, startAtRefusedTask, startAtRefusal)
	if notice.Kind != "next-change-workspace" || notice.Role != claim.RoleImplementer || notice.ShimAnswer != strconv.Quote(startAtRefusal) {
		t.Fatalf("the notice = %+v, want a next-change-workspace notice of the implementer carrying the shim's words in quotes", notice)
	}
	payload, err := record.NoticeOf(notice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := record.NewOutboxRow("LEGION-208", payload, time.Now()); err != nil {
		t.Fatalf("the outbox refuses the notice: %v", err)
	}
}

// The hook answers only once its notice is durable, since the machine marks the task told on that
// answer alone (supervise's tellStartRefused). An enqueue that cannot commit is answered as the
// failure it is, so the task is told again at its next refusal. An answer of nil means the task's
// notice is durable when the hook returns, queued by this call or by an earlier call for the same
// task (TestAStartAtBranchRefusalIsToldOncePerTask).
func TestAStartAtBranchRefusalHookAnswersOnlyADurableNotice(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "U"})
	w := &workflowRuntime{pool: pool, records: records, log: quietLogger()}

	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if err := w.startAtRefused(ended, startAtRefusedClaim, startAtRefusedTask, startAtRefusal); err == nil {
		t.Fatal("startAtRefused answered nil for a notice whose enqueue could not commit, want its error")
	}
	if notices := noticesOf(t, pool, "LEGION-208"); notices != 0 {
		t.Fatalf("%d notices queued after the enqueue that could not commit, want none", notices)
	}

	if err := w.startAtRefused(context.Background(), startAtRefusedClaim, startAtRefusedTask, startAtRefusal); err != nil {
		t.Fatalf("startAtRefused: %v", err)
	}
	if notices := noticesOf(t, pool, "LEGION-208"); notices != 1 {
		t.Fatalf("%d notices queued when startAtRefused returned nil, want its one notice durable by then", notices)
	}
}

// The owning architect is told of each task's refused start once, also where the machine asks for
// the telling again: its own mark (supervise's StartAt.Told) reaches the store only with the
// delivery's next write, so a machine built again over the stored row, after the store refused
// that write for good, or a daemon that stopped before that write, calls the hook again for the same
// claim and task, also once a rewrite of the task's text gave it a new delivery id (supervise's
// rotateTaskID). Each such call queues no second notice and answers nil, so the machine marks the
// task told. A refusal of another task of the claim, of a later phase entry, is a notice of its
// own.
func TestAStartAtBranchRefusalIsToldOncePerTask(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "U"})
	w := &workflowRuntime{pool: pool, records: records, log: quietLogger()}

	rewritten := startAtRefusedTask
	rewritten.ID = "outbox:7:rewritten"
	for call, task := range []supervise.Delivery{startAtRefusedTask, startAtRefusedTask, rewritten} {
		if err := w.startAtRefused(context.Background(), startAtRefusedClaim, task, startAtRefusal); err != nil {
			t.Fatalf("call %d of startAtRefused (delivery %s): %v", call+1, task.ID, err)
		}
		if notices := noticesOf(t, pool, "LEGION-208"); notices != 1 {
			t.Fatalf("%d notices after call %d of startAtRefused for one task (delivery %s), want its one notice", notices, call+1, task.ID)
		}
	}

	next := startAtRefusedTask
	next.ID, next.Entry = "outbox:9", startAtRefusedTask.Entry+1
	if err := w.startAtRefused(context.Background(), startAtRefusedClaim, next, startAtRefusal); err != nil {
		t.Fatalf("startAtRefused for another task: %v", err)
	}
	if notices := noticesOf(t, pool, "LEGION-208"); notices != 2 {
		t.Fatalf("%d notices after a refusal of another task, want a notice of its own", notices)
	}
}
