package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// INFRA-979 plan row 75: the daemon's attestation write appends attestation.recorded, a record of
// the family step.recorded and plan.recorded are of: a row of the event log no issue owns, which
// the outbox publishes on notifications.dispatch.record.<PROJECT>.<KEY>.attestation.recorded and
// the event store keeps in events.dispatch_records. The test reads the rows as JSON rather than
// through this package's types, so the same file builds against main, where the write appends
// none: that run is its control.

// attestationRecord is one attestation.recorded row of the event log: whether an issue owns it,
// its seq, its actor and its payload.
type attestationRecord struct {
	IssueKey *string
	Seq      int
	Actor    struct{ Kind, ID string }
	Payload  map[string]any
}

// attestationRecords is every attestation.recorded row whose payload names issue, oldest first.
func attestationRecords(t *testing.T, database *store.Store, issue string) []attestationRecord {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select issue_key, seq, actor, payload from events
		where type = 'attestation.recorded' and payload ->> 'issue' = $1 order by id`, issue)
	if err != nil {
		t.Fatalf("read the attestation records of %s: %v", issue, err)
	}
	defer rows.Close()
	var records []attestationRecord
	for rows.Next() {
		var record attestationRecord
		var actor, payload []byte
		if err := rows.Scan(&record.IssueKey, &record.Seq, &actor, &payload); err != nil {
			t.Fatalf("scan an attestation record of %s: %v", issue, err)
		}
		if err := json.Unmarshal(actor, &record.Actor); err != nil {
			t.Fatalf("decode an attestation record's actor: %v", err)
		}
		if err := json.Unmarshal(payload, &record.Payload); err != nil {
			t.Fatalf("decode an attestation record's payload: %v", err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the attestation records of %s: %v", issue, err)
	}
	return records
}

// issueSequence is the issue's last_seq and updated_at, which an event the issue owns moves.
func issueSequence(t *testing.T, database *store.Store, issue string) (int64, time.Time) {
	t.Helper()
	var seq int64
	var updated time.Time
	if err := database.Pool.QueryRow(context.Background(), `select last_seq, updated_at from issues where key = $1`, issue).
		Scan(&seq, &updated); err != nil {
		t.Fatalf("read the sequence of %s: %v", issue, err)
	}
	return seq, updated
}

// The daemon's write of an attestation appends exactly one attestation.recorded record: a row no
// issue owns, at seq 0, its actor the daemon's session and its payload the issue, the key and the
// fact, held (pending, model.HeldRecordEventTypes) from the outbox of a build that does not know
// the kind. It moves neither the issue's last_seq nor its updated_at, and the issue's events list
// holds no attestation.recorded. The same write again, which sets nothing, appends none, and so
// does a write of a lower attempt; a later attempt's different fact appends one more, carrying
// that attempt's verdict, and a write with no report carries report null.
func TestAnAttestationWriteAppendsOneEventEachTimeItSetsTheFact(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createTestIssue(t, handler, "LEG", "Attested work")
	step := uuid.NewString()
	body := attestationBody(daemonSessionOf("LEG"), step, "pass")

	put := func(what string, body map[string]any) {
		t.Helper()
		if written := putAttestationAt(t, handler, "/api/v2", issue, "1/a/c/1", body); written.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s, want 200", what, written.Code, written.Body.String())
		}
	}
	seqBefore, updatedBefore := issueSequence(t, database, issue)
	put("the first write", body)
	records := attestationRecords(t, database, issue)
	if len(records) != 1 {
		t.Fatalf("the first write appended %d attestation.recorded, want 1", len(records))
	}
	want := map[string]any{
		"issue": issue, "generation": float64(1), "task": "a", "attester": "c", "place": float64(1), "step": step,
		"entry": float64(1), "attempt": float64(1), "source_head": hexOf("a"), "read_head": hexOf("c"),
		"verdict": "pass", "report": body["report"], "pending": true,
	}
	if got := records[0]; got.IssueKey != nil || got.Seq != 0 || got.Actor.Kind != "session" || got.Actor.ID != "legion-daemon:LEG" ||
		!sameJSON(got.Payload, want) {
		t.Fatalf("the record is %+v, want a row no issue owns at seq 0, the daemon's session's, with payload %v", got, want)
	}
	if seqAfter, updatedAfter := issueSequence(t, database, issue); seqAfter != seqBefore || !updatedAfter.Equal(updatedBefore) {
		t.Fatalf("the write moved %s from last_seq %d and updated_at %s to %d and %s, want neither moved",
			issue, seqBefore, updatedBefore, seqAfter, updatedAfter)
	}
	if listed := issueEventsOfType(t, handler, issue, "attestation.recorded"); len(listed) != 0 {
		t.Fatalf("the issue's events list holds %d attestation.recorded, want none: no issue owns a record", len(listed))
	}

	put("the same write again", body)
	lower := attestationBody(daemonSessionOf("LEG"), uuid.NewString(), "fail")
	lower["attempt"] = 0
	put("a write of a lower attempt", lower)
	if records := attestationRecords(t, database, issue); len(records) != 1 {
		t.Fatalf("a write that sets nothing appended: %d attestation.recorded, want 1", len(records))
	}

	later := attestationBody(daemonSessionOf("LEG"), uuid.NewString(), "fail")
	later["attempt"] = 2
	delete(later, "report")
	put("a later attempt's write", later)
	records = attestationRecords(t, database, issue)
	if len(records) != 2 {
		t.Fatalf("the later attempt's write: %d attestation.recorded, want 2", len(records))
	}
	if last := records[1].Payload; last["attempt"] != float64(2) || last["verdict"] != "fail" || last["step"] != later["step"] {
		t.Fatalf("the later attempt's record carries %v, want attempt 2, verdict fail and its step", last)
	} else if report, held := last["report"]; !held || report != nil {
		t.Fatalf("a write with no report carries report %v (present %t), want null", report, held)
	}
}

// sameJSON reports whether got holds exactly the members of want, each equal.
func sameJSON(got, want map[string]any) bool {
	if len(got) != len(want) {
		return false
	}
	for name, value := range want {
		if held, ok := got[name]; !ok || held != value {
			return false
		}
	}
	return true
}
