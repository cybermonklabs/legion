package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// TestTheNoticeConsumerReadsTheListenersStopExceptions runs the real (*outbox).rehold
// consumer over the delivery_failed exception bytes captured from the listener's
// full-stream stop process test. It proves the daemon reads the captured bytes
// without errNoticeException and re-holds a notice carried in that exact wire shape.
func TestTheNoticeConsumerReadsTheListenersStopExceptions(t *testing.T) {
	t.Parallel()
	fixturePath := filepath.Join("testdata", "stop-exceptions", "delivery-failed.json")
	captured, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read captured stop exception fixture %s: %v", fixturePath, err)
	}

	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	clock := time.Now()
	runner := &outbox{
		log:             quietLogger(),
		pool:            pool,
		dispatchProject: "LEGION",
		records:         records,
		notices:         &holderPublisher{},
		supervisor:      sup,
		project:         "legion",
		now:             func() time.Time { return clock },
	}

	// 1. Run (*outbox).rehold directly on the verbatim captured bytes from row 2.
	if err := runner.rehold(context.Background(), captured); err != nil {
		t.Fatalf("rehold rejected captured stop-exception fixture: %v", err)
	}

	// 2. Verify the exact captured wire shape re-holds a daemon notice into Postgres.
	var outer map[string]any
	if err := json.Unmarshal(captured, &outer); err != nil {
		t.Fatalf("decode captured outer envelope: %v", err)
	}
	payloadRaw, _ := outer["payload"].(string)
	var inner map[string]any
	if err := json.Unmarshal([]byte(payloadRaw), &inner); err != nil {
		t.Fatalf("decode captured exception payload: %v", err)
	}
	noticePayload, err := json.Marshal(record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "review_round_cap"})
	if err != nil {
		t.Fatalf("encode notice payload: %v", err)
	}
	inner["original_topic"] = architectTopic(t, "LEGION-1")
	inner["payload_summary"] = "pr-blocked on LEGION-2"
	inner["payload"] = string(noticePayload)
	inner["dedupe_key"] = "legion-outbox:11"
	rewrittenInner, err := json.Marshal(inner)
	if err != nil {
		t.Fatalf("re-encode exception payload: %v", err)
	}
	outer["payload"] = string(rewrittenInner)
	routed, err := json.Marshal(outer)
	if err != nil {
		t.Fatalf("re-encode outer envelope: %v", err)
	}
	if err := runner.rehold(context.Background(), routed); err != nil {
		t.Fatalf("rehold failed on notice in captured stop-exception shape: %v", err)
	}
	if got := queuedNotices(t, pool); len(got) != 1 {
		t.Fatalf("queued notice count = %d (%v), want 1 re-held notice from captured stop-exception shape", len(got), got)
	}

	// 3. Control: a malformed fixture fails with errNoticeException.
	if err := runner.rehold(context.Background(), []byte(`{"event_id":"","source":"not-envoy","payload":"{}"}`)); !errors.Is(err, errNoticeException) {
		t.Fatalf("malformed exception returned %v, want %v", err, errNoticeException)
	}
}
