package record

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// Frozen contract of the previous daemon's strict role_failure decoder.
type roleFailureBeforeTaskSidecar struct {
	Kind    string     `json:"kind"`
	Role    claim.Role `json:"role"`
	Task    string     `json:"task,omitempty"`
	Session string     `json:"session,omitempty"`
	Cause   string     `json:"cause"`
	Detail  string     `json:"detail,omitempty"`
	Launch  uint64     `json:"launch"`
	At      time.Time  `json:"at"`
}

func decodeRoleFailureBeforeTaskSidecar(payload []byte) (roleFailureBeforeTaskSidecar, error) {
	var f roleFailureBeforeTaskSidecar
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	err := dec.Decode(&f)
	return f, err
}

func TestRoleFailureTaskRollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := releaseBefore(t, 20270102002505)
	const issue = "LEGION-402"
	const legacy = `{"kind":"process_lost","role":"implementer","task":"default/work","session":"test-session","cause":"lost","detail":"test detail","launch":3,"at":"2026-12-01T10:00:00Z"}`
	var legacyID int64
	inTx(t, st, func(tx pgx.Tx) {
		must(t, tx.QueryRow(ctx, `insert into outbox (kind, issue, next_at, attempts, last_error, payload)
			values ('role_failure', $1, now(), 0, '', $2::jsonb) returning id`, issue, legacy).Scan(&legacyID))
	})
	readPayload := func(id int64) []byte {
		t.Helper()
		var payload []byte
		must(t, st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(&payload))
		return payload
	}
	legacyBefore := readPayload(legacyID)
	want, err := decodeRoleFailureBeforeTaskSidecar(legacyBefore)
	must(t, err)
	inline := bytes.Replace(legacyBefore, []byte(`{`), []byte(`{"task_binding":"fixture-inline-binding",`), 1)
	if _, err := decodeRoleFailureBeforeTaskSidecar(inline); err == nil || !strings.Contains(err.Error(), `unknown field "task_binding"`) {
		t.Fatal("the rollback decoder must reject an inline binding")
	}

	_, err = st.Migrate(ctx)
	must(t, err)
	if !bytes.Equal(readPayload(legacyID), legacyBefore) {
		t.Fatal("the migration changed an ordinary legacy payload")
	}
	observed := RoleFailureTask{
		Claim: "fixture-claim", Incarnation: "fixture-incarnation", Detail: "fixture-private\x00detail",
		EndedAt: time.Date(2026, 12, 1, 10, 0, 0, 123456789, time.UTC),
	}
	resolved := RoleFailureTask{Binding: "fixture-resolved-binding"}
	records := NewStore()
	queue := func(failure RoleFailure, ref RoleFailureTask) int64 {
		t.Helper()
		var id int64
		inTx(t, st, func(tx pgx.Tx) {
			row, err := NewRoleFailureOutboxRow(issue, failure, ref, failure.At)
			must(t, err)
			id, err = records.EnqueueID(ctx, tx, row)
			must(t, err)
			if err := SaveRoleFailureTask(ctx, tx, id, ref); err != nil {
				t.Fatal("could not store the private task record")
			}
		})
		return id
	}
	newID := queue(RoleFailure(want), resolved)
	got, err := decodeRoleFailureBeforeTaskSidecar(readPayload(newID))
	if err != nil || got != want {
		t.Fatal("the rollback decoder could not read the task of the newly queued failure")
	}
	failure := RoleFailure(want)
	failure.Task, failure.Detail = "", ""
	pendingID := queue(failure, observed)
	got, err = decodeRoleFailureBeforeTaskSidecar(readPayload(pendingID))
	if err != nil || got != roleFailureBeforeTaskSidecar(failure) {
		t.Fatal("the rollback decoder could not read the new failure without its private observation")
	}
	checkSidecar := func(tx pgx.Tx, id int64, want RoleFailureTask) {
		t.Helper()
		got, err := ReadRoleFailureTask(ctx, tx, id)
		if err != nil || got != want {
			t.Fatalf("row %d did not return its exact task record", id)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		checkSidecar(tx, legacyID, RoleFailureTask{})
		checkSidecar(tx, newID, resolved)
		checkSidecar(tx, pendingID, observed)
		if err := SaveRoleFailureTask(ctx, tx, pendingID, resolved); err != nil {
			t.Fatal("could not freeze the resolved binding")
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		at := time.Now().UTC()
		// The previous release's record lane selected only this kind of failure.
		rollback, err := records.DueRows(ctx, tx, "LEGION", issue, []OutboxKind{"role_failure"}, at)
		must(t, err)
		if len(rollback) != 1 || rollback[0].ID != legacyID {
			t.Fatalf("the previous publisher selected %d failures; it must select only the ordinary legacy row", len(rollback))
		}
		current, err := records.DueRows(ctx, tx, "LEGION", issue, LaneKinds(LaneRecord), at)
		must(t, err)
		if len(current) != 3 {
			t.Fatalf("the current publisher selected %d failures; it must select all three rows", len(current))
		}
		for _, row := range current {
			payload, err := DecodeOutboxPayload(row)
			must(t, err)
			expected := RoleFailure(want)
			if row.ID == pendingID {
				expected = failure
			}
			if payload != expected {
				t.Fatalf("the current publisher did not decode the stored failure in row %d", row.ID)
			}
		}
	})
	var closed pgx.Tx
	inTx(t, st, func(tx pgx.Tx) {
		checkSidecar(tx, pendingID, resolved)
		_, err := tx.Exec(ctx, `delete from outbox where id = $1`, pendingID)
		must(t, err)
		checkSidecar(tx, pendingID, RoleFailureTask{})
		closed = tx
	})
	if _, err := ReadRoleFailureTask(ctx, closed, pendingID); !errors.Is(err, pgx.ErrTxClosed) {
		t.Fatal("a failed private read did not propagate its error")
	}
}
