package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

func TestPauseHoldMeasurementReplaysThePinnedProjectWideStatement(t *testing.T) {
	t.Parallel()
	texts := readStatementTexts(t, "testdata/claims-statements-at-main.txt")["internal/store Store.PausePodHoldsSince 1"]
	pinned, err := pinnedPauseHoldBaseline(texts)
	if err != nil || !strings.Contains(pinned, "oc.token = owed.claim") {
		t.Fatalf("select the pinned project-wide pause statement: err=%v", err)
	}
	drifted := strings.ReplaceAll(pinned, "oc.token = owed.claim", "oc.role = owed.role")
	partlyDrifted := strings.Replace(pinned, "oc.token = owed.claim", "oc.role = owed.role", 1)
	for _, tc := range []struct {
		name  string
		texts []string
	}{{"missing", nil}, {"duplicate", []string{pinned, pinned}}, {"unrelated", []string{"select $1, $2, $3, $4"}}, {"drifted", []string{drifted}}, {"partly drifted", []string{partlyDrifted}}} {
		if _, err := pinnedPauseHoldBaseline(tc.texts); err == nil {
			t.Errorf("accepted the %s pause baseline", tc.name)
		}
	}
	ctx := context.Background()
	st := migratedStore(t)
	meter := pgplan.New(t, "claims")
	now := time.Now()
	err = TransactWith(ctx, st.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var readOnly string
		if err := tx.QueryRow(ctx, "show transaction_read_only").Scan(&readOnly); err != nil {
			return err
		}
		if readOnly != "on" {
			t.Errorf("baseline transaction read_only = %q, want on", readOnly)
		}
		rows, err := meter.Tx(tx).Query(ctx, pinned, "ALPHA", now.Add(-time.Hour), now, []string(nil))
		if err != nil {
			return err
		}
		rows.Close()
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	sent := meter.Statements()
	if len(sent) != 1 || sent[0].SQL != pinned || len(sent[0].Args) != 4 || len(sent[0].Measured) != 2 {
		t.Fatalf("sent %d statements; want the pinned statement with four arguments and both plans", len(sent))
	}
}
