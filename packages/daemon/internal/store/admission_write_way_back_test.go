package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const admissionWriteWayBackSQL = "admission_write_way_back.sql"

var statusRowKindsBeforeTheAdmissionWrite = []string{"ordinary", "person-handover", "reassert", "hand-over", "close", "next-change-todo"}

type statusWriteBeforeTheAdmissionWrite struct {
	Kind            string `json:"kind"`
	Status          string `json:"status"`
	ObservedStatus  string `json:"observedStatus"`
	Reason          string `json:"reason,omitempty"`
	HandOverTree    string `json:"handOverTree,omitempty"`
	HandOverLinger  uint64 `json:"handOverLinger,omitempty"`
	CloseGeneration uint64 `json:"closeGeneration,omitempty"`
	ObservedSeq     int64  `json:"observedSeq,omitempty"`
}

func decodedBeforeTheAdmissionWrite(payload []byte) (statusWriteBeforeTheAdmissionWrite, error) {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	var write statusWriteBeforeTheAdmissionWrite
	if err := decoder.Decode(&write); err != nil {
		return write, err
	}
	if !slices.Contains(statusRowKindsBeforeTheAdmissionWrite, write.Kind) {
		return write, fmt.Errorf("outbox status write has unknown kind %q", write.Kind)
	}
	return write, nil
}

func TestTheAdmissionWriteWayBackLetsTheReleaseBeforeWriteItsProjectsAdmissions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	const admission = `{"kind":"admission","status":"in_progress","observedStatus":"todo","admissionGeneration":3}`
	queued := []struct{ issue, payload string }{
		{"LEGION-208", admission},
		{"LEGION-209", `{"kind":"ordinary","status":"testing","observedStatus":"in_progress"}`},
		{"OTHER-7", admission},
	}
	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, q := range queued {
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('dispatch_status', $1, $2, 2, $3, 'held')`, q.issue, q.payload, at); err != nil {
			t.Fatalf("insert the status write of %s: %v", q.issue, err)
		}
	}
	payloads := func() map[string][]byte {
		t.Helper()
		rows, err := store.Pool().Query(ctx, `select issue, payload from outbox where kind = 'dispatch_status' order by id`)
		if err != nil {
			t.Fatalf("read the status rows: %v", err)
		}
		defer rows.Close()
		read := map[string][]byte{}
		for rows.Next() {
			var issue string
			var payload []byte
			if err := rows.Scan(&issue, &payload); err != nil {
				t.Fatalf("scan a status row: %v", err)
			}
			read[issue] = payload
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the status rows: %v", err)
		}
		if len(read) != len(queued) {
			t.Fatalf("the outbox holds %d status rows, want %d: nothing to compare", len(read), len(queued))
		}
		return read
	}
	const standing = `select concat_ws(' ', id, issue, attempts, next_at, last_error) from outbox order by id`
	rowsBefore := rowsAsText(t, store, standing)

	before := payloads()
	for _, issue := range []string{"LEGION-208", "OTHER-7"} {
		if _, err := decodedBeforeTheAdmissionWrite(before[issue]); err == nil {
			t.Fatalf("the release before decodes the admission write of %s before the way back: %s; want it refused, or this test cannot see the fault", issue, before[issue])
		}
	}

	for run := 1; run <= 2; run++ {
		if _, err := store.Pool().Exec(ctx, procedureSQL(t, admissionWriteWayBackSQL, "LEGION"), pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		after := payloads()
		write, err := decodedBeforeTheAdmissionWrite(after["LEGION-208"])
		if err != nil {
			t.Fatalf("run %d: the release before refuses LEGION-208's write after the way back: %v\n%s", run, err, after["LEGION-208"])
		}
		if want := (statusWriteBeforeTheAdmissionWrite{Kind: "ordinary", Status: "in_progress", ObservedStatus: "todo"}); write != want {
			t.Errorf("run %d: the release before reads LEGION-208's write as %+v, want the ordinary write it queues at a promotion, %+v", run, write, want)
		}
		if !bytes.Equal(after["LEGION-209"], before["LEGION-209"]) {
			t.Errorf("run %d: the way back changed LEGION-209's ordinary write from %s to %s", run, before["LEGION-209"], after["LEGION-209"])
		}
		if _, err := decodedBeforeTheAdmissionWrite(after["OTHER-7"]); err == nil {
			t.Errorf("run %d: the way back for LEGION rewrote OTHER's admission write too: %s", run, after["OTHER-7"])
		}
		if got := rowsAsText(t, store, standing); !slices.Equal(got, rowsBefore) {
			t.Errorf("run %d: the rows read %v after the way back, want only their payloads changed: %v", run, got, rowsBefore)
		}
	}
}
