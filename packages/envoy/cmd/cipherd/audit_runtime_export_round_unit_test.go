//go:build multiprocess

package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
)

// The statements of an export discovery as the relay records them (the store's
// discoverAuditExport and readCandidates, and the highest-committed horizon read the
// export-highest-committed-fence mutant adds), and the lag sampler's cursor read.
const (
	discoveryBeginSQL   = "begin isolation level repeatable read read only"
	discoveryBoundSQL   = "select set_config('idle_in_transaction_session_timeout', '30s', true)"
	discoveryStateSQL   = "select g.state, c.phase, c.xact_id::text, c.last_id,\n\t\t\tpg_snapshot_xmin(pg_current_snapshot())::text, pg_snapshot_xmax(pg_current_snapshot())::text\n\t\tfrom audit_generations g join audit_export_cursor c on c.source_generation = g.id\n\t\twhere g.id = $1"
	discoveryLegacySQL  = "select id, at from audit where source_generation = $1 and xact_id is null and id > $2::bigint order by id limit $3"
	discoveryXidSQL     = "select xact_id::text, id, at from audit where source_generation = $1 and xact_id is not null\n\t\t\tand (xact_id, id) > ($2::text::xid8, $3::bigint) and xact_id < $4::text::xid8 order by audit.xact_id, audit.id limit $5"
	discoveryHorizonSQL = "select coalesce(max(xact_id::text::numeric)::text,'0') from audit where source_generation=$1"
	samplerCursorSQL    = "select source_generation, phase, xact_id::text, last_id from audit_export_cursor"
)

// A discovery offers the rows its keyset reads answered, the legacy phase's and the xid phase's,
// and no other: its bound's, its generation-state read's and any other read's row is no
// candidate. The discovery is the first by its BEGIN to have ended after the time given; one
// still open, one begun before, a later one and the lag sampler offer nothing. A discovery with
// no keyset read, or one whose answer never ended, is unrecorded, whatever its rows.
func TestADiscoveryOffersTheRowsOfItsKeysetReadsAndNoOther(t *testing.T) {
	t.Parallel()
	after := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	read := func(sql string, rows int) pgrelay.Statement {
		return pgrelay.Statement{SQL: sql, Rows: rows, End: after.Add(time.Hour)}
	}
	// discovery begins begin from after and ends end from it, zero for still open, with reads
	// between its generation-state read and its COMMIT.
	discovery := func(conn int, begin, end time.Duration, reads ...pgrelay.Statement) pgrelay.Transaction {
		statements := append([]pgrelay.Statement{read(discoveryBeginSQL, 0), read(discoveryBoundSQL, 1), read(discoveryStateSQL, 1)}, reads...)
		tx := pgrelay.Transaction{Conn: conn, Begin: after.Add(begin), Statements: append(statements, read("commit", 0))}
		if end != 0 {
			tx.End = after.Add(end)
		}
		return tx
	}
	cases := []struct {
		name     string
		reads    []pgrelay.Statement
		offered  int
		recorded bool
	}{
		{"keyset reads that answered no row, beside a horizon read that answered one", []pgrelay.Statement{read(discoveryHorizonSQL, 1), read(discoveryLegacySQL, 0), read(discoveryXidSQL, 0)}, 0, true},
		{"rows in the xid read", []pgrelay.Statement{read(discoveryLegacySQL, 0), read(discoveryXidSQL, 2)}, 2, true},
		{"rows only in the legacy read", []pgrelay.Statement{read(discoveryLegacySQL, 3), read(discoveryXidSQL, 0)}, 3, true},
		{"no keyset read", nil, 0, false},
		{"an xid read whose answer never ended", []pgrelay.Statement{read(discoveryLegacySQL, 0), {SQL: discoveryXidSQL, Rows: 1}}, 1, false},
	}
	earlier := discovery(1, -time.Minute, -50*time.Second, read(discoveryXidSQL, 5))
	open := discovery(2, time.Second, 0, read(discoveryXidSQL, 4))
	sampler := pgrelay.Transaction{Conn: 5, Begin: after.Add(1500 * time.Millisecond), End: after.Add(1600 * time.Millisecond), Statements: []pgrelay.Statement{read(samplerCursorSQL, 6)}}
	later := discovery(4, 4*time.Second, 5*time.Second, read(discoveryXidSQL, 9))
	for _, c := range cases {
		judged := discovery(3, 2*time.Second, 3*time.Second, c.reads...)
		got, ok := exportDiscoveryAfter([]pgrelay.Transaction{later, sampler, earlier, open, judged}, after)
		if !ok || !got.end.Equal(judged.End) {
			t.Errorf("%s: the discovery found = %+v (found %v), want the first ended one past after, which ended at %v", c.name, got, ok, judged.End)
			continue
		}
		if got.offered != c.offered || got.recorded != c.recorded {
			t.Errorf("%s: offered %d, recorded %v; want %d, %v", c.name, got.offered, got.recorded, c.offered, c.recorded)
		}
	}
	if got, ok := exportDiscoveryAfter([]pgrelay.Transaction{sampler, earlier, open}, after); ok {
		t.Errorf("with no discovery ended past after, one is found: %+v", got)
	}
}
