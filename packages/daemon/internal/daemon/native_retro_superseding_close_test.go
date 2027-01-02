package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAQueuedNativeRetroWakeCannotStartTheArchitectAfterASupersedingVerifiedClose(t *testing.T) {
	t.Parallel()
	r := newNativeRetroFindingRig(t)
	original := r.stopArchitect()
	r.awaitProcessGone("original architect", *original.Locator)
	r.closeIssue(nil)

	r.holdFindingStarts()
	findingA := r.keepFinding("The retrospective found an omission after the first verified Close.", "retro-first-close-finding")
	r.awaitWakeAck(findingA, findingA.wake.Sequence)
	rowA, generationA := queuedNativeRetroStartAtClose(t, r, r.closedAt)

	closedAtB, generationB := publishNativeRetroCloseBeyondMissedReopen(t, r)
	if generationA != generationB {
		t.Fatalf("start row %d serves workflow generation %d, but Close B serves %d; the generation fence would mask the Close fence", rowA, generationA, generationB)
	}

	ctx, token := t.Context(), r.token(r.architect)
	readArchitect := func() supervise.Claim {
		t.Helper()
		c, found, err := r.st.ClaimOfProject(ctx, r.project, token)
		if err != nil || !found {
			t.Fatalf("read architect claim %s: found %t, %v", token, found, err)
		}
		return c
	}
	before := readArchitect()
	if before.State != supervise.StateQueued || before.Locator != nil || before.Session != r.original.Session ||
		before.StopHolds() || before.StoppedStartRow >= rowA || before.LastStartRow >= rowA {
		t.Fatalf("before releasing start %d, architect is %s (process %t, session %s, last start %d, stop row %d); want the original session absent and able to start", rowA, before.State, before.Locator != nil, before.Session, before.LastStartRow, before.StoppedStartRow)
	}
	if got := r.releaseFindingStarts(); got != rowA {
		t.Fatalf("released finding start %d, want Close A's row %d", got, rowA)
	}
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the daemon to settle the exact start queued under Close A", func() bool {
		var remains bool
		if err := r.pool.QueryRow(ctx, `select exists(select 1 from outbox where id = $1)`, rowA).Scan(&remains); err != nil {
			t.Fatal(err)
		}
		return !remains
	})
	if after := readArchitect(); after.LastStartRow != before.LastStartRow || after.Generation != before.Generation ||
		after.State != supervise.StateQueued || after.Locator != nil {
		t.Fatalf("settling Close A's row %d left architect %s at start row %d, process generation %d; want it to remain absent at row %d, generation %d", rowA, after.State, after.LastStartRow, after.Generation, before.LastStartRow, before.Generation)
	}

	r.holdFindingStarts()
	findingB := r.keepFinding("The retrospective found a separate omission after the second verified Close.", "retro-second-close-finding")
	r.awaitWakeAck(findingB, findingB.wake.Sequence)
	rowB, freshGeneration := queuedNativeRetroStartAtClose(t, r, closedAtB)
	if rowB <= rowA || freshGeneration != generationB {
		t.Fatalf("finding under Close B queued row %d for workflow generation %d; want a row newer than %d for generation %d", rowB, freshGeneration, rowA, generationB)
	}
	if got := r.releaseFindingStarts(); got != rowB {
		t.Fatalf("released finding start %d, want Close B's row %d", got, rowB)
	}
	r.awaitFinding(findingB)
	after := readArchitect()
	if after.LastStartRow != rowB || after.Generation <= before.Generation {
		t.Fatalf("Close B's finding reached the architect at row %d, process generation %d; want row %d and a generation newer than %d", after.LastStartRow, after.Generation, rowB, before.Generation)
	}
	starts := 0
	for _, registration := range r.agents.role(r.architect.key, string(r.architect.role)).Registrations {
		if registration.Generation == after.Generation {
			starts++
		}
	}
	if starts != 1 {
		t.Fatalf("the architect registered %d processes for Close B's row %d at generation %d, want one", starts, rowB, after.Generation)
	}
}

func queuedNativeRetroStartAtClose(t *testing.T, r *nativeRetroFindingRig, closedAt time.Time) (id int64, generation uint64) {
	t.Helper()
	r.requireQueuedFindingStarts(1)
	var authorizedAt *time.Time
	err := r.pool.QueryRow(t.Context(), `select id, (payload->>'generation')::bigint, (payload->>'retroCloseAt')::timestamptz
		from outbox`+findingStartRows+` and payload->>'retroWake' = 'true'`, r.issue.key).Scan(&id, &generation, &authorizedAt)
	if err != nil || authorizedAt == nil || !authorizedAt.Equal(closedAt) {
		t.Fatalf("queued native retrospective start %d has Close %v, want %s: %v", id, authorizedAt, closedAt, err)
	}
	return id, generation
}

func publishNativeRetroCloseBeyondMissedReopen(t *testing.T, r *nativeRetroFindingRig) (time.Time, uint64) {
	t.Helper()
	ctx, key := t.Context(), r.issue.key
	snapshot, err := r.client.WorkflowSnapshot(ctx, key)
	if err != nil || snapshot.Open || snapshot.Status != record.DoneStatus {
		t.Fatalf("Dispatch must show Close A before the next close: open %t, status %q, %v", snapshot.Open, snapshot.Status, err)
	}
	r.board.storeNextOf(key, func(seq int64) map[string]any {
		return map[string]any{
			"issue_key": key, "project": r.cfg.Project, "seq": seq, "type": "issue.updated", "notify": true, "created_at": time.Now().UTC(),
			"actor": map[string]string{"kind": "user", "id": "fixture-person"},
			"payload": map[string]any{"key": key, "status": "in_progress", "title": "An idle pod", "rank": "U",
				"labels": []string{"legion"}, "resolved_repo": liveRepo, "closed_at": nil, "changed": []string{"status", "closed_at"}},
		}
	})
	closedAt := time.Now().UTC().Truncate(time.Microsecond)
	if !closedAt.After(r.closedAt) {
		t.Fatalf("Close B at %s must follow Close A at %s", closedAt, r.closedAt)
	}
	revision, event, id := r.board.storeNextOf(key, func(seq int64) map[string]any {
		return map[string]any{
			"issue_key": key, "project": r.cfg.Project, "seq": seq, "type": "issue.closed", "notify": true, "created_at": closedAt,
			"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(r.cfg.Project)},
			"payload": map[string]any{"key": key, "status": record.DoneStatus, "title": "An idle pod", "rank": "U",
				"labels": []string{"legion"}, "resolved_repo": liveRepo, "closed_at": closedAt,
				"close": map[string]string{"disposition": "verified", "request_id": uuid.NewString()}},
		}
	})
	snapshot.Revision = revision
	r.board.showWorkflow(key, snapshot)
	r.publish("notifications.dispatch.issue."+key+".issue.closed", "dispatch", id, string(event))

	var generation uint64
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "verified Close B and its native retrospective to authorize a wake", func() bool {
		current, err := store.ReadOnly(ctx, r.pool, "read Close B and its retrospective", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			root, err := r.records.Issue(ctx, tx, key)
			if err != nil || root == nil || !root.VerifiedClosedRoot() || !root.ClosedOnChecksAt.Equal(closedAt) {
				return false, err
			}
			generation = root.ArchitectGeneration()
			takes, _, err := record.NativeRetroWakeStatus(ctx, tx, key, r.clock.Now(), closedAt)
			return takes, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return current
	})
	return closedAt, generation
}
