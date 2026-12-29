package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var approvalStateTables = []string{"issues", "design_gates", "readmitted_approvals", "parked_decisions", "outbox", "processed_events", "claims", "pending_task_deliveries"}

type sentCatchUp struct {
	Row     int64
	Key     string
	Topic   string
	Payload json.RawMessage
}

var bothDesignSteps = []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec}

func (c *publishedCatchUp) sentAs() sentCatchUp {
	c.t.Helper()
	payload, err := json.Marshal(c.sent.payload)
	if err != nil {
		c.t.Fatal(err)
	}
	return sentCatchUp{Row: c.row.ID, Key: c.sent.key, Topic: c.sent.topic, Payload: payload}
}

func (c *publishedCatchUp) refusedByTheRecipient(sent sentCatchUp, report string) {
	c.t.Helper()
	ended := expiredNotice().with(c.t, "a catch-up that the recipient refused", "a-stored-notice-"+report, func(body *listenerwire.RoleLaneException) {
		body.Reason, body.OriginalTopic, body.PayloadSummary, body.Payload, body.DedupeKey =
			listenerwire.ReasonRecipientRefused, sent.Topic, "catch-up on INFRA-12", string(sent.Payload), sent.Key
	})
	c.acknowledged(c.publish(ended))
	if n := c.givenUp(); n != 0 {
		c.t.Fatalf("the intake kept %d failure records of the stored notice %s, want none", n, report)
	}
}

func (c *publishedCatchUp) approvalsAre(when string, want ...string) {
	c.t.Helper()
	if got := approvalRowsOf(c.t, c.pool); !slices.Equal(got, want) {
		c.t.Fatalf("the approvals %s = %q, want %q", when, got, want)
	}
}

func approvalStateFile(t *testing.T, name string) string {
	t.Helper()
	dir := os.Getenv("APPROVAL_STATE_DIR")
	if dir == "" {
		t.Fatal("APPROVAL_STATE_DIR names the directory of the saved states")
	}
	return filepath.Join(dir, name)
}

func saveApprovalState(t *testing.T, pool *store.Pool, name string, sent map[string]sentCatchUp) {
	t.Helper()
	var out strings.Builder
	for _, table := range approvalStateTables {
		fmt.Fprintf(&out, "%s\t\n", table)
		rows, err := pool.Query(t.Context(), "select row_to_json(kept)::text from "+table+" kept order by 1")
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		for _, line := range lines {
			fmt.Fprintf(&out, "%s\t%s\n", table, line)
		}
	}
	if err := os.WriteFile(approvalStateFile(t, name+".state"), []byte(out.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(approvalStateFile(t, name+".sent.json"), encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("state %s:\n%s", name, out.String())
}

func loadApprovalState(t *testing.T, pool *store.Pool, name string) map[string]sentCatchUp {
	t.Helper()
	file, err := os.Open(approvalStateFile(t, name+".state"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "set local session_replication_role = replica"); err != nil {
			return err
		}
		lines := bufio.NewScanner(file)
		lines.Buffer(nil, 16<<20)
		for lines.Scan() {
			table, row, _ := strings.Cut(lines.Text(), "\t")
			if row == "" {
				if _, err := tx.Exec(ctx, "delete from "+table); err != nil {
					return err
				}
				continue
			}
			var columns string
			if err := tx.QueryRow(ctx, `select string_agg(quote_ident(column_name), ',' order by ordinal_position) from information_schema.columns
				where table_schema = current_schema() and table_name = $1 and is_generated = 'NEVER' and $2::jsonb ? column_name`, table, row).Scan(&columns); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf("insert into %s (%s) overriding system value select %s from jsonb_populate_record(null::%s, $1::jsonb)",
				table, columns, columns, table), row); err != nil {
				return fmt.Errorf("load a row of %s: %w", table, err)
			}
		}
		if err := lines.Err(); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "select setval(pg_get_serial_sequence('outbox', 'id'), 1000 + (select coalesce(max(id), 0) from outbox))")
		return err
	}); err != nil {
		t.Fatalf("load the state %s: %v", name, err)
	}
	encoded, err := os.ReadFile(approvalStateFile(t, name+".sent.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sent map[string]sentCatchUp
	if err := json.Unmarshal(encoded, &sent); err != nil {
		t.Fatal(err)
	}
	return sent
}

func approvalRowsOf(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select concat_ws(' ', step, artifact, approved_version || '/' || latest_version,
		case when claimed_by is not null then 'claimed' end, case when held_by_delivery is not null then 'held by ' || held_by_delivery end)
		from readmitted_approvals order by step`)
	if err != nil {
		t.Fatalf("read the approvals: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the approvals: %v", err)
	}
	return owed
}
