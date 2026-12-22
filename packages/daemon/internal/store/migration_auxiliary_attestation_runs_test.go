package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const auxiliaryAttestationRunsVersion = 20261222053219

func TestAuxiliaryAttestationWayBackRefusesUndrainedStarts(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, auxiliaryAttestationRunsVersion)
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('supervise', 'LEGION-901', '{"op":"start","tree":"LEGION-901","role":"tester","task":"Test A.","planTask":"a","generation":1,"phase":"testing","entry":5}', 0, now(), ''),
		('supervise', 'LEGION-902', '{"op":"start","tree":"LEGION-902","role":"tester","task":"Read B again.","planTask":"a","generation":1,"phase":"testing","entry":6,"auxiliary":true}', 0, now(), '')`)
	conn := openWayBackConn(t, st)
	wayBack := wayBackOf(t, auxiliaryAttestationRunsVersion, "auxiliary attestation runs")
	_, err := conn.run(t, wayBack, "")
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "P0001" || !strings.Contains(pgErr.Message, "drain extra attestation starts") {
		t.Fatalf("rollback with an extra start returned %v, want a refusal to roll back until it drains", err)
	}
	execAll(t, st, `delete from outbox where issue = 'LEGION-902'`)
	if _, err := conn.run(t, wayBack, ""); err != nil {
		t.Fatalf("ordinary starts alone must not prevent rollback: %v", err)
	}
	if _, err := conn.run(t, wayBack, ""); err != nil {
		t.Fatalf("the way back must run again after removing the column and migration record: %v", err)
	}
	if got := rowsAsText(t, st, `select issue from outbox order by issue`); len(got) != 1 || got[0] != "LEGION-901" {
		t.Fatalf("the guard changed an ordinary start: %v", got)
	}
}
