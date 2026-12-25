package store

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const blockedCycleWayBackSQL = "blocked_cycle_way_back.sql"

type blockedRowBeforeTheCycle struct {
	Issue     string   `json:"issue"`
	BlockedBy []string `json:"blockedBy"`
}

func blockedBeforeTheCycle(payload []byte) ([]blockedRowBeforeTheCycle, error) {
	var notice struct {
		Blocked json.RawMessage `json:"blocked"`
	}
	if err := json.Unmarshal(payload, &notice); err != nil {
		return nil, err
	}
	if notice.Blocked == nil {
		return nil, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(notice.Blocked))
	decoder.DisallowUnknownFields()
	var rows []blockedRowBeforeTheCycle
	err := decoder.Decode(&rows)
	return rows, err
}

func withCycles(t *testing.T, payload []byte, cycles map[string]string) []byte {
	t.Helper()
	var notice map[string]json.RawMessage
	if err := json.Unmarshal(payload, &notice); err != nil {
		t.Fatalf("decode the queued notice: %v", err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(notice["blocked"], &rows); err != nil {
		t.Fatalf("decode the blocked rows of the queued notice: %v", err)
	}
	for _, row := range rows {
		if cycle, named := cycles[row["issue"].(string)]; named {
			row["cycle"] = cycle
		}
	}
	blocked, err := json.Marshal(rows)
	if err != nil {
		t.Fatalf("encode the blocked rows: %v", err)
	}
	notice["blocked"] = blocked
	edited, err := json.Marshal(notice)
	if err != nil {
		t.Fatalf("encode the queued notice: %v", err)
	}
	return edited
}

func TestTheBlockedCycleWayBackLetsTheReleaseBeforeDecodeItsProjectsTicks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	queued := map[string]record.ControllerNotice{
		"LEGION": {Kind: record.TickNotice, Blocked: []record.BlockedIssue{
			{Issue: "LEGION-100", BlockedBy: []string{"LEGION-101"}},
			{Issue: "LEGION-101", BlockedBy: []string{"LEGION-100"}},
			{Issue: "LEGION-120", BlockedBy: []string{"LEGION-900"}},
		}},
		"OTHER": {Kind: record.TickNotice, Blocked: []record.BlockedIssue{
			{Issue: "OTHER-2", BlockedBy: []string{"OTHER-1"}},
		}},
	}
	cycles := map[string]map[string]string{"LEGION": {"LEGION-101": "LEGION-100"}, "OTHER": {"OTHER-2": "OTHER-1"}}
	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for project, notice := range queued {
		row, err := record.NewOutboxRow(project, notice, at)
		if err != nil {
			t.Fatalf("queue the tick of %s: %v", project, err)
		}
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, 0, $4, '')`, string(row.Kind), row.Issue, withCycles(t, row.Payload, cycles[project]), row.NextAt); err != nil {
			t.Fatalf("insert the tick of %s: %v", project, err)
		}
	}
	payloads := func() map[string][]byte {
		t.Helper()
		rows, err := store.Pool().Query(ctx, `select issue, payload from outbox where kind = 'controller_notice' order by id`)
		if err != nil {
			t.Fatalf("read the notice rows: %v", err)
		}
		defer rows.Close()
		read := map[string][]byte{}
		for rows.Next() {
			var issue string
			var payload []byte
			if err := rows.Scan(&issue, &payload); err != nil {
				t.Fatalf("scan a notice row: %v", err)
			}
			read[issue] = payload
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the notice rows: %v", err)
		}
		if len(read) != len(queued) {
			t.Fatalf("the outbox holds notice rows of %d projects, want %d: nothing to compare", len(read), len(queued))
		}
		return read
	}

	for project, payload := range payloads() {
		if _, err := blockedBeforeTheCycle(payload); err == nil {
			t.Fatalf("the release before decodes the tick of %s before the way back: %s; want it refused, or this test cannot see the fault", project, payload)
		}
	}

	for run := 1; run <= 2; run++ {
		if _, err := store.Pool().Exec(ctx, procedureSQL(t, blockedCycleWayBackSQL, "LEGION"), pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		after := payloads()
		if _, err := blockedBeforeTheCycle(after["OTHER"]); err == nil {
			t.Errorf("run %d: the way back for LEGION took the cycle off OTHER's tick too: %s", run, after["OTHER"])
		}
		decoded, err := blockedBeforeTheCycle(after["LEGION"])
		if err != nil {
			t.Fatalf("run %d: the release before refuses the tick of LEGION after the way back: %v\n%s", run, err, after["LEGION"])
		}
		var want []blockedRowBeforeTheCycle
		for _, row := range queued["LEGION"].Blocked {
			want = append(want, blockedRowBeforeTheCycle{Issue: row.Issue, BlockedBy: row.BlockedBy})
		}
		if !reflect.DeepEqual(decoded, want) {
			t.Errorf("run %d: the release before reads the blocked rows of LEGION's tick as\n%+v\nwant the rows queued, in their order\n%+v", run, decoded, want)
		}
	}
}
