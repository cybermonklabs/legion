package store

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// attestationRecordWayBackSQL is the procedure's executable artifact, shared with operators.
const attestationRecordWayBackSQL = "attestation_record_way_back.sql"

// planRecordBeforeTheAttesters is record.PlanRecord as the release before this one declares it:
// every field of this release's shape but each task's Attesters. It is a copy because that
// release's type is not in the tree. That release decodes a plan_record row strictly
// (record.DecodeOutboxPayload, DisallowUnknownFields), so a row this shape refuses is a row it
// fails at every attempt. It holds the attestation_record kind in no lane and leaves such a row
// alone, but it writes task_attestations and queues no record of them, so a row left in place
// would send Dispatch a stale fact at the roll forward: the way back deletes those rows.
type planRecordBeforeTheAttesters struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	Source     string `json:"source"`
	*PlanDocumentBeforeTheNeeds
	Tasks []planRecordTaskBeforeTheAttesters `json:"tasks"`
}

type planRecordTaskBeforeTheAttesters struct {
	ID    string    `json:"id"`
	Steps []string  `json:"steps"`
	Needs *[]string `json:"needs,omitempty"`
}

// decodedBeforeTheAttesters is the release before's strict decode of a plan_record payload.
func decodedBeforeTheAttesters(payload []byte) (planRecordBeforeTheAttesters, error) {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	var plan planRecordBeforeTheAttesters
	err := decoder.Decode(&plan)
	return plan, err
}

// The way back of the release that publishes attestations deletes each queued attestation_record
// row of the project that rolls back and takes `attesters` off each task of each of its queued
// plan_record rows, so the release before decodes each plan row it finds and sends its plan as this
// release queued it, and finds no row of a kind it does not know. The rows here are this release's
// (record.NewOutboxRow): an owner's plan of two tasks, one attested by the other's step, and an
// attestation, of LEGION; and the same of OTHER, whose daemon stays on this release. Before the
// statements LEGION's plan row fails the release before's decode, which is the fault the way back
// answers. After them, LEGION's plan row decodes to the plan queued and LEGION holds no attestation
// row, while OTHER's rows stand as queued. A second run changes nothing.
func TestTheAttestationWayBackLetsTheReleaseBeforeDecodeItsProjectsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	plan := func(id string) record.PlanRecord {
		return record.PlanRecord{ID: id, Generation: 2, Source: "owner",
			PlanDocument: &record.PlanDocument{ArtifactID: "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b", Version: 3},
			Tasks: []record.PlanRecordTask{
				{ID: "ui", Steps: []string{"implementer", "tester"}, Needs: &[]string{"api"}, Attesters: &[]record.PlanAttester{}},
				{ID: "api", Steps: []string{"implementer", "reviewer"}, Needs: &[]string{},
					Attesters: &[]record.PlanAttester{{Task: "api", Place: 2}, {Task: "ui", Place: 2}}},
			}}
	}
	attestation := record.AttestationRecord{Generation: 2, Task: "api", Attester: "ui", Place: 2,
		Step: "7a8b9c0d-1e2f-5a3b-8c4d-5e6f7a8b9c0d", Entry: 4, Attempt: 1,
		SourceHead: "1111111111111111111111111111111111111111", ReadHead: "2222222222222222222222222222222222222222", Verdict: "pass"}
	queued := []struct {
		issue   string
		payload record.OutboxPayload
	}{
		{"LEGION-1", plan("4d5e6f70-8192-5cad-9e0f-3a4b5c6d7e8f")},
		{"LEGION-1", attestation},
		{"OTHER-7", plan("6e7f8091-a2b3-5c4d-9e5f-6a7b8c9d0e1f")},
		{"OTHER-7", attestation},
	}
	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, q := range queued {
		row, err := record.NewOutboxRow(q.issue, q.payload, at)
		if err != nil {
			t.Fatalf("queue the %T of %s: %v", q.payload, q.issue, err)
		}
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, 0, $4, '')`, string(row.Kind), row.Issue, row.Payload, row.NextAt); err != nil {
			t.Fatalf("insert the %T of %s: %v", q.payload, q.issue, err)
		}
	}
	rowsOf := func(kind record.OutboxKind) map[string][]byte {
		t.Helper()
		rows, err := store.Pool().Query(ctx, `select issue, payload from outbox where kind = $1 order by id`, string(kind))
		if err != nil {
			t.Fatalf("read the %s rows: %v", kind, err)
		}
		defer rows.Close()
		read := map[string][]byte{}
		for rows.Next() {
			var issue string
			var payload []byte
			if err := rows.Scan(&issue, &payload); err != nil {
				t.Fatalf("scan a %s row: %v", kind, err)
			}
			read[issue] = payload
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the %s rows: %v", kind, err)
		}
		return read
	}

	before := rowsOf(record.OutboxKindPlanRecord)
	beforeAttestations := rowsOf(record.OutboxKindAttestationRecord)
	if len(before) != 2 || len(beforeAttestations) != 2 {
		t.Fatalf("the outbox holds plan rows of %d issues and attestation rows of %d, want 2 and 2: nothing to compare",
			len(before), len(beforeAttestations))
	}
	for issue, payload := range before {
		if _, err := decodedBeforeTheAttesters(payload); err == nil {
			t.Fatalf("the release before decodes the plan row of %s before the way back: %s; want it refused, or this test cannot see the fault", issue, payload)
		}
	}

	// psql sends each completed statement on one connection and closes it on error. Sending the
	// whole file in one simple-protocol request would give it an implicit transaction.
	sql := procedureSQL(t, attestationRecordWayBackSQL, "LEGION")
	runWayBack := func() error {
		conn := otherSession(t, store, "attestation way back")
		defer func() {
			closeCtx, cancel := testwait.TeardownContext(t)
			defer cancel()
			_ = conn.Close(closeCtx)
		}()
		for statement := range strings.SplitAfterSeq(sql, ";\n") {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if _, err := conn.Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol); err != nil {
				return err
			}
		}
		return nil
	}
	const constraint = "reject_stripped_attesters"
	if _, err := store.Pool().Exec(ctx, `alter table outbox add constraint reject_stripped_attesters check
		(kind <> 'plan_record' or issue <> 'LEGION-1' or jsonb_path_exists(payload, '$.tasks[*].attesters'))`); err != nil {
		t.Fatalf("make the plan update fail: %v", err)
	}
	if err := runWayBack(); !refusedBy(err, "23514", constraint) {
		t.Fatalf("way back with an update failure returned %v, want a violation of %s", err, constraint)
	}
	if got := rowsOf(record.OutboxKindAttestationRecord); !reflect.DeepEqual(got, beforeAttestations) {
		t.Fatalf("the failed plan update left %d attestation rows, want the same %d as before the way back", len(got), len(beforeAttestations))
	}
	if got := rowsOf(record.OutboxKindPlanRecord); !reflect.DeepEqual(got, before) {
		t.Fatalf("the failed plan update changed the plan rows: got %d, want the same %d as before the way back", len(got), len(before))
	}
	if _, err := store.Pool().Exec(ctx, `alter table outbox drop constraint reject_stripped_attesters`); err != nil {
		t.Fatalf("let the plan update run again: %v", err)
	}

	for run := 1; run <= 2; run++ {
		if err := runWayBack(); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		attestations := rowsOf(record.OutboxKindAttestationRecord)
		if _, held := attestations["LEGION-1"]; held {
			t.Errorf("run %d: LEGION still holds an attestation row after the way back: %s", run, attestations["LEGION-1"])
		}
		if _, held := attestations["OTHER-7"]; !held {
			t.Errorf("run %d: the way back for LEGION deleted OTHER's attestation row too", run)
		}
		plans := rowsOf(record.OutboxKindPlanRecord)
		if _, err := decodedBeforeTheAttesters(plans["OTHER-7"]); err == nil {
			t.Errorf("run %d: the way back for LEGION took the attesters off OTHER's plan row too: %s", run, plans["OTHER-7"])
		}
		decoded, err := decodedBeforeTheAttesters(plans["LEGION-1"])
		if err != nil {
			t.Fatalf("run %d: the release before refuses the plan row of LEGION-1 after the way back: %v\n%s", run, err, plans["LEGION-1"])
		}
		queuedPlan := plan("4d5e6f70-8192-5cad-9e0f-3a4b5c6d7e8f")
		want := planRecordBeforeTheAttesters{ID: queuedPlan.ID, Generation: queuedPlan.Generation, Source: queuedPlan.Source,
			PlanDocumentBeforeTheNeeds: &PlanDocumentBeforeTheNeeds{ArtifactID: queuedPlan.ArtifactID, Version: queuedPlan.Version}}
		for _, task := range queuedPlan.Tasks {
			want.Tasks = append(want.Tasks, planRecordTaskBeforeTheAttesters{ID: task.ID, Steps: task.Steps, Needs: task.Needs})
		}
		if !reflect.DeepEqual(decoded, want) {
			t.Errorf("run %d: the release before reads the plan row of LEGION-1 as\n%+v\nwant the plan queued, its tasks in their order\n%+v", run, decoded, want)
		}
	}
}
