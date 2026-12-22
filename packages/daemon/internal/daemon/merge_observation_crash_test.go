package daemon

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Stop a real daemon run at the outbox's existing finish seam: the conflict reader's merge
// transaction has committed, but its read row has not settled. Its next boot uses the same
// PostgreSQL database, retries that durable row and keeps the same one close read.
func TestACrashBeforeSettlementKeepsOneMerge(t *testing.T) {
	t.Parallel()
	rig := newDequeueRig(t)
	// The test changes due and lease times in PostgreSQL without waking a lane. Use a
	// short interval so the real sweep notices those changes without a 30-second wait.
	rig.o.outboxSweep = time.Second
	issue := rig.seed(t, phase.Merging, supervise.StateSuspended, false)
	applyReady := make(chan func(context.Context, string, string, intake.Fact) (intake.Result, error), 1)
	rig.o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		applyReady <- apply
	}
	// Do not let close settlement race the stop boundary being tested.
	rig.o.holdOutbox = func(row record.OutboxRow) bool { return row.Kind == record.OutboxKindCloseRead }
	committed, release := make(chan int64, 1), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	rig.o.failOutboxFinish = func(row record.OutboxRow) error {
		if row.Issue != issue.key || row.Kind != record.OutboxKindConflictConfirm {
			return nil
		}
		committed <- row.ID
		<-release
		return errors.New("the daemon stopped before the read row settled")
	}
	rig.boot(t)
	t.Cleanup(letGo)
	apply := testwait.Receive(t, "the booted daemon's own fact handler", applyReady)
	mergedAt := time.Now().UTC().Truncate(time.Microsecond)
	rig.github.mu.Lock()
	rig.github.pulls[issue.number].mergedAt = mergedAt
	rig.github.mu.Unlock()
	rig.github.answer(issue.number, dequeueMerged)
	// A first conflict read owes the authoritative read under test. Advance only its row's
	// due time; the read's metadata must remain newer than the boot's merge-state answer.
	if _, err := apply(context.Background(), "github", "first-conflict-before-merge", intake.PullRequestMergeability{
		Repo: startedAgainRepo, Number: issue.number, HeadSHA: issue.head, Base: "main",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		ReadAt: time.Now().UTC(), Rules: &record.BaseRules{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(context.Background(), "update outbox set next_at = now() where issue = $1 and kind = 'conflict_confirm'", issue.key); err != nil {
		t.Fatal(err)
	}
	rowID := testwait.Receive(t, "the read's committed merge before its outbox settlement", committed)
	before := readIssue(t, rig.pool, issue.key)
	if before.Phase != phase.Verifying || before.Merge.SHA != dequeueHead(7000+issue.number) || before.Merge.Head != issue.head || !before.Merge.MergedAt.Equal(mergedAt) {
		t.Fatalf("the merge was not committed at the stop boundary: %+v", before)
	}
	var closeID int64
	if err := rig.pool.QueryRow(context.Background(), "select id from outbox where issue = $1 and kind = 'close_read'", issue.key).Scan(&closeID); err != nil {
		t.Fatal(err)
	}
	if got := outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindConflictConfirm); got != 1 {
		t.Fatalf("the committed read has %d unsettled rows, want one", got)
	}
	// Cancel the actual run before releasing finish, so no successful settlement is possible.
	rig.d.cancel()
	letGo()
	rig.d.stop()
	// A dead runner's lease eventually expires. Move only that lease into the past, retaining
	// its token and payload, as the existing outbox crash fixtures do.
	if _, err := rig.pool.Exec(context.Background(), "update outbox set lease_until = now() - interval '1 minute' where id = $1", rowID); err != nil {
		t.Fatal(err)
	}
	rebindHeldPorts(t, &rig.cfg)
	rig.rt = fake.NewRuntime()
	rig.rt.InPod = true
	rig.o.runtime = fakeRuntime(rig.rt, &built{}).runtime
	rig.o.failOutboxFinish = nil
	rig.d = startDaemonLogging(t, rig.cfg, rig.o, slog.New(slog.NewJSONHandler(rig.logs, nil)))
	testwait.Receive(t, "the restarted daemon's own fact handler", applyReady)
	testwait.Eventually(t, "the restarted daemon finishing the durable merge read", func() bool {
		return outboxRowsOfKind(t, rig.pool, issue.key, record.OutboxKindConflictConfirm) == 0
	})
	after := readIssue(t, rig.pool, issue.key)
	if after.Phase != phase.Verifying || after.Merge != before.Merge {
		t.Fatalf("the restart changed the committed merge: %+v -> %+v", before.Merge, after.Merge)
	}
	var afterCloseID int64
	if err := rig.pool.QueryRow(context.Background(), "select id from outbox where issue = $1 and kind = 'close_read'", issue.key).Scan(&afterCloseID); err != nil {
		t.Fatal(err)
	}
	if afterCloseID != closeID || outboxWrites(t, rig.pool, issue.key, record.OutboxKindCloseRead) != 1 {
		t.Fatalf("the restart replaced or repeated the merge settlement: close read %d -> %d", closeID, afterCloseID)
	}
}
