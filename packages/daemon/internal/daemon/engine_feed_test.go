package daemon

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestEngineFeedProjectsTheCurrentStatus(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	const project = "TEST"
	status := func(event, revision, epoch int, mode, status string) []byte {
		return fmt.Appendf(nil, `{"event_id":"dispatch-%d","event_seq":%d,"type":"issue.status_changed","issue_key":"TEST-215","project":"TEST","revision":%d,"run_epoch":%d,"mode":%q,"mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":{"old_status":"backlog","new_status":%q,"writer_kind":"person","reason":"direct","request_id":null,"previous_run_epoch":1}}`, event, event, revision, epoch, mode, status)
	}
	apply := func(ctx context.Context, wire []byte) {
		t.Helper()
		if _, err := applyEngineFeedEvent(ctx, pool, project, wire); err != nil {
			t.Fatal(err)
		}
	}
	apply(ctx, status(4, 6, 2, "a2", "todo"))
	apply(ctx, status(5, 5, 1, "a1", "backlog"))
	got, found, err := record.ReadEngineIssue(ctx, pool, "TEST-215")
	if err != nil || !found || got.Mode != "a2" || got.Status != "todo" || got.RunEpoch != 2 || got.AppliedEventSeq != 4 {
		t.Fatalf("typed status projection = %+v, found %t, error %v", got, found, err)
	}
}
