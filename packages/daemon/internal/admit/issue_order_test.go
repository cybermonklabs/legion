package admit

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// dispatch://INFRA-6597 separates an issue's start from its merge: Dispatch's issue now carries
// merge_after, the issues whose merge must complete before its own merge enters the queue, beside
// blocked_by, the issues whose completion its start waits for. The daemon admits on blocked_by
// alone. These are the daemon's half of the verification's c-start-now, run on the daemon's own
// decoder and admission pass; the release check runs the same cases through a deployed daemon.

// orderEvent is the bytes of one issue.updated Dispatch sends for key, todo and labelled legion,
// ranked rank, with the two relation lists given, decoded through the daemon's own decoder of
// Dispatch's issue events (intake.DecodeDispatchEvent), as its live delivery is.
func orderEvent(t *testing.T, key string, seq int64, rank string, blockedBy, mergeAfter []string) intake.DispatchIssue {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"key": key, "status": "todo", "title": key, "rank": rank, "priority": nil,
		"labels": []string{"legion"}, "resolved_repo": "acme/widgets", "claim": nil,
		"blocked_by": blockedBy, "merge_after": mergeAfter,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"id": seq, "issue_key": key, "seq": seq, "type": "issue.updated", "notify": true,
		"actor":      map[string]string{"kind": "user", "id": "smoke"},
		"created_at": fixedNow.Format(time.RFC3339), "payload": json.RawMessage(payload),
	})
	if err != nil {
		t.Fatal(err)
	}
	fact, _, err := intake.DecodeDispatchEvent(testProject, key, raw)
	if err != nil {
		t.Fatalf("decode %s's event: %v", key, err)
	}
	issue, ok := fact.(intake.DispatchIssue)
	if !ok {
		t.Fatalf("%s's event decoded to %T, want an issue fact", key, fact)
	}
	return issue
}

// An issue whose only wait is a merge order starts while its predecessor is still open: a merge
// order holds the merge, which the merge window's check judges, and never the start. The same
// predecessor named in blocked_by holds the start until it is done. Both read the bytes Dispatch
// sends through the daemon's decoder, so a decoder that read merge_after as a blocker fails the
// first case.
func TestAMergeOrderAloneHoldsNoStart(t *testing.T) {
	const root, predecessor = "LEGION-301", "LEGION-300"
	for _, row := range []struct {
		name       string
		blockedBy  []string
		mergeAfter []string
		want       []record.Slot
	}{
		{name: "a merge order alone starts it", mergeAfter: []string{predecessor},
			want: []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}}},
		{name: "the same wait as blocked_by holds it", blockedBy: []string{predecessor}},
		{name: "both lists hold it by blocked_by", blockedBy: []string{predecessor}, mergeAfter: []string{predecessor}},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			seedWaiting(t, pool, root, "A")
			seedMirror(t, pool, root, "todo")
			seedMirror(t, pool, predecessor, "in_progress")
			applyMirrored(t, pool, admission, "order", orderEvent(t, root, 2, "A", row.blockedBy, row.mergeAfter), engineStub{})
			assertSlots(t, pool, row.want)
		})
	}
}

// A listed order is no wait: two roots whose board order is reversed, with no link between them,
// both start while admission has room for both. A promotion that followed the listed order, or
// read it as a wait, would leave the root listed second waiting on the first.
func TestAReversedListedOrderStartsBothRootsWithRoom(t *testing.T) {
	const listedFirst, listedSecond = "LEGION-311", "LEGION-310"
	pool := migratedPool(t)
	admission := quiet(t, 2)
	// LEGION-311 was filed after LEGION-310 and moved above it on the board.
	seedWaiting(t, pool, listedFirst, "A")
	seedWaiting(t, pool, listedSecond, "B")
	seedMirror(t, pool, listedFirst, "todo")
	seedMirror(t, pool, listedSecond, "todo")

	tick(t, pool, admission, "tick")

	assertSlots(t, pool, []record.Slot{
		{Issue: listedFirst, Index: 0, AdmittedAt: fixedNow},
		{Issue: listedSecond, Index: 1, AdmittedAt: fixedNow},
	})
}
