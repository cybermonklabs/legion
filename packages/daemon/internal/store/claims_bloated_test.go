package store

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg/claimseed"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// todayStepAgentClaims is record.Postgres.StepAgentClaims' statement at main before
// 20261212112335_claims_live_walks: the tree's architects through claims_tree.
const todayStepAgentClaims = `select token from claims where issue = $1 and state <> 'retired'
		union
		select token from claims where role = 'architect' and tree = (select tree from issues where key = $1) and state <> 'retired'
		order by token`

// todayIdlePods is Store.IdlePods' statement, the text it sends, sent without liveRead: the form
// main sends, which plans under the server's own random_page_cost.
const todayIdlePods = `select distinct issue from claims
			where project = $1 and not retired and state not in ('failed', 'suspended') and issue <> '' order by issue`

// bloatedRow is one statement as the bloated test measured it, in one plan form.
type bloatedRow struct {
	regime, read string
	measured     pgplan.Measurement
}

// claimsScans is each scan of claims plan holds, as `Index Scan claims_live`.
func claimsScans(t *testing.T, plan []byte) []string {
	t.Helper()
	var scans []string
	for _, node := range pgplan.Scans(t, plan, "claims") {
		scans = append(scans, strings.TrimSpace(node.Type+" "+node.Index))
	}
	return scans
}

// walkFailures is each way statement's measurements fail to walk claims through one of indexes
// with at most maxBlocks shared blocks a call: a sequential scan of claims, a scan of an index
// outside indexes, or more blocks.
func walkFailures(t *testing.T, statement *pgplan.Statement, indexes []string, maxBlocks int64) []string {
	t.Helper()
	var failures []string
	for _, measured := range statement.Measured {
		for _, seq := range pgplan.SeqScans(t, measured.Plan, "claims") {
			failures = append(failures, fmt.Sprintf("the %s plan scans claims whole: %s", measured.Form, seq))
		}
		for _, scan := range pgplan.IndexScans(t, measured.Plan, "claims") {
			if !slices.Contains(indexes, scan.Index) {
				failures = append(failures, fmt.Sprintf("the %s plan reads claims through %s, not one of %v", measured.Form, scan.Index, indexes))
			}
		}
		blocks := pgplan.SharedBlocks(t, measured.Plan)
		if total := blocks.Hit + blocks.Read; total > maxBlocks {
			failures = append(failures, fmt.Sprintf("the %s plan reads %d shared blocks, more than %d", measured.Form, total, maxBlocks))
		}
	}
	return failures
}

// The idle tick's read of its candidates (Store.IdlePods), the read of a fact's agents
// (record.Postgres.StepAgentClaims) and the record route's read of its claims (Store.RecordClaimsTx,
// whose live arm reads the project's live claims) on a claims table of INFRA's shape
// (claimseed.Visible), each beside main's form of it, through the states INFRA's table went through:
//
//   - Stale: before its vacuum of 2026-12-12T11:24Z. claims_live and claims_issue deduplicate their
//     entries, as they did before 20261212112335_claims_live_walks. pg_class counts the pages the
//     table had when it was analyzed, while its heap grew 35 times over with dead rows
//     (claimseed.Round) that a snapshot held from before them keeps every scan from marking or
//     pruning, as production's scans did not mark them (claims_live returned 44,767 entries a scan
//     for 3,148 heap rows fetched). Each new read walks its indexes, at most one heap block for
//     each entry they hold. Main's IdlePods, the same statement without liveRead, scans the whole
//     heap: PostgreSQL 18 costs that scan at 118,021 against 119,235 for a bitmap of claims_live
//     on this seed, the choice production's parallel scan made. Main's StepAgentClaims reads every
//     entry of the tree in claims_tree, its retired claims and dead copies too.
//   - Regrown: the snapshot ends, `vacuum (analyze) claims` removes the dead rows and gives
//     pg_class the heap's true pages and live count, as production's vacuum did, and the heap keeps
//     its pages. Then the migration's alters turn deduplication off on claims_live and claims_issue,
//     rewriting nothing, and the dead copies grow back (claimseed.Round with no bulk) while no vacuum
//     runs, as they grow back while autovacuum is starved. Main's forms run first: main's IdlePods
//     and main's RecordClaimsTx (liveRead with random_page_cost alone) plan bitmaps of claims_live,
//     which read every dead entry on each call and mark none, and main's StepAgentClaims still
//     walks claims_tree. With fresh statistics, liveRead's random_page_cost alone plans IdlePods
//     and RecordClaimsTx as main's bitmaps too, so each is held to at most a block for each entry
//     its keys hold, dead ones included, as in the stale state; StepAgentClaims as well.
//   - Vacuumed: `vacuum (analyze) claims` again. Each new read reads no more rows than its keys
//     hold, and main's StepAgentClaims still reads every claim of the tree.
//
// Every read takes at most a heap block for each row it reads (RecordClaimsTx three: the claim,
// and the two levels of claim_launches its record probes for each claim), beside its index pages.
// The seed writes 1.6 million rows and a heap of about 110,000 pages, too large for each CI run: it
// skips without LEGION_CLAIMS_MEASURE.
func TestIdlePodsAndStepAgentClaimsReadTheirIndexesOnABloatedClaimsTable(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_CLAIMS_MEASURE") == "" {
		t.Skip("LEGION_CLAIMS_MEASURE is unset: the seed writes a heap of about 110,000 pages, too large for each CI run; set it to 1 to measure")
	}
	ctx := context.Background()
	dsn := migratedStoreTemplate.Clone(t, "legion_store_bloated")
	// The indexes as production held them before claims_live_walks altered them.
	seedDatabase(t, dsn, `alter index claims_live set (deduplicate_items = on);
alter index claims_issue set (deduplicate_items = on)`, claimseed.Visible)

	held, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	snapshot, err := held.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	var issues int
	if err := snapshot.QueryRow(ctx, "select count(*) from issues").Scan(&issues); err != nil {
		t.Fatal(err)
	}
	// rounds is every round of the dead rows, with bulk dead rows of the key INFRA-0, and their delete.
	rounds := func(bulk int) []string {
		var all []string
		for r := range claimseed.Rounds {
			all = append(all, claimseed.Round(r, bulk))
		}
		return append(all, claimseed.DeleteDead)
	}
	seedDatabase(t, dsn, rounds(claimseed.DeadBulk)...)

	meter := pgplan.New(t, "claims")
	st := meteredStore(t, dsn, meter)
	// The record's issues: its own, INFRA-7, and its tree's root, INFRA-1.
	recordIssues := []string{"INFRA-7", "INFRA-1"}
	var live, issueClaims, treeArchitects, recordIssueClaims int64
	var relpages, heapPages, indexPages int64
	if err := held.QueryRow(ctx, `select (select count(*) from claims where project = 'infra' and not retired),
			(select count(*) from claims where issue = 'INFRA-7'),
			(select count(*) from claims where tree = 'INFRA-1' and role = 'architect' and not retired),
			(select count(*) from claims where issue = any($1)),
			(select relpages from pg_class where relname = 'claims'),
			pg_relation_size('claims') / current_setting('block_size')::bigint,
			(pg_relation_size('claims_live') + pg_relation_size('claims_issue') + pg_relation_size('claims_architect') +
				pg_total_relation_size('pending_task_deliveries')) / current_setting('block_size')::bigint`, recordIssues).
		Scan(&live, &issueClaims, &treeArchitects, &recordIssueClaims, &relpages, &heapPages, &indexPages); err != nil {
		t.Fatal(err)
	}
	t.Logf("stale: %d live claims of 18,642; pg_class counts %d pages of a heap of %d; INFRA-7 holds %d claims, its tree INFRA-1 %d live architects, and INFRA-7 and INFRA-1 %d claims; the indexes read and the deliveries hold %d pages",
		live, relpages, heapPages, issueClaims, treeArchitects, recordIssueClaims, indexPages)
	if heapPages < 30*relpages {
		t.Fatalf("the heap holds %d pages, under 30 times the %d pg_class counts: the seed is not bloated", heapPages, relpages)
	}

	var rows []bloatedRow
	// measure sends call through st, measured alone, and answers its one statement that reads
	// claims, keeping each of its plan forms as a row of the state.
	measure := func(state, read string, call func() error) *pgplan.Statement {
		t.Helper()
		meter.Reset()
		if err := call(); err != nil {
			t.Fatalf("%s, %s: %v", state, read, err)
		}
		sent := meter.Statements()
		if len(sent) != 1 || len(sent[0].Measured) != 2 {
			t.Fatalf("%s, %s sent %d statements that read claims, want one measured in both plan forms", state, read, len(sent))
		}
		for _, measured := range sent[0].Measured {
			rows = append(rows, bloatedRow{regime: state, read: read, measured: measured})
		}
		return sent[0]
	}
	// sendAlone sends sql with args in a transaction of st's pool after settings, closing its rows.
	sendAlone := func(sql string, settings []string, args ...any) func() error {
		return func() error {
			return Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
				for _, setting := range settings {
					if _, err := tx.Exec(ctx, "set local "+setting); err != nil {
						return err
					}
				}
				rows, err := tx.Query(ctx, sql, args...)
				if err != nil {
					return err
				}
				rows.Close()
				return rows.Err()
			})
		}
	}
	entriesOf := func(claims int64) int64 { return claims * (claimseed.Copies + 2) }
	type read struct {
		name, today string
		call        func() error
		todayCall   func() error
		indexes     []string
		// keys is the rows the read's keys hold, entries the entries its indexes hold of them while
		// every dead copy stands, and blocksPerRow the blocks it reads for each row.
		keys         pgplan.Bound
		entries      int64
		blocksPerRow int64
	}
	reads := []read{
		{
			name: "IdlePods", today: "main's form, without liveRead",
			call:      func() error { _, err := st.IdlePods(ctx, "infra"); return err },
			todayCall: sendAlone(todayIdlePods, nil, "infra"),
			indexes:   []string{"claims_live"},
			keys:      pgplan.Bound{Scans: []pgplan.Scan{{Index: "claims_live", Key: []string{"project"}, Rows: live}}},
			entries:   entriesOf(live), blocksPerRow: 1,
		},
		{
			name: "StepAgentClaims", today: "main's form, through claims_tree",
			call: func() error {
				return Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := record.NewStore().StepAgentClaims(ctx, tx, "INFRA-7")
					return err
				})
			},
			todayCall: sendAlone(todayStepAgentClaims, nil, "INFRA-7"),
			indexes:   []string{"claims_issue", "claims_architect"},
			keys: pgplan.Bound{Scans: []pgplan.Scan{
				{Index: "claims_issue", Key: []string{"issue"}, Rows: issueClaims},
				{Index: "claims_architect", Key: []string{"tree"}, Rows: treeArchitects},
			}},
			entries: entriesOf(issueClaims + treeArchitects), blocksPerRow: 1,
		},
		{
			name: "RecordClaimsTx", today: "main's form, random_page_cost alone",
			call: func() error {
				return Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := st.RecordClaimsTx(ctx, tx, "infra", recordIssues)
					return err
				})
			},
			todayCall: sendAlone("("+claimSelect+" where c.project = $1 and not c.retired) union all ("+
				claimSelect+" where c.issue = any($2) and c.project = $1 and c.retired) order by token",
				[]string{"random_page_cost = " + liveReadPageCost}, "infra", recordIssues),
			indexes: []string{"claims_live", "claims_issue"},
			keys: pgplan.Bound{Scans: []pgplan.Scan{
				{Index: "claims_live", Key: []string{"project"}, Rows: live},
				{Index: "claims_issue", Key: []string{"issue", "project"}, Rows: recordIssueClaims},
			}},
			entries: entriesOf(live + recordIssueClaims), blocksPerRow: 3,
		},
	}
	defer func() {
		var table strings.Builder
		table.WriteString("| State | Read | Plan form | Scans of claims | Shared blocks | Rows read | ms |\n| --- | --- | --- | --- | ---: | ---: | ---: |\n")
		for _, row := range rows {
			blocks := pgplan.SharedBlocks(t, row.measured.Plan)
			fmt.Fprintf(&table, "| %s | %s | %s | %s | %d | %d | %.1f |\n", row.regime, row.read, row.measured.Form,
				strings.Join(claimsScans(t, row.measured.Plan), ", "), blocks.Hit+blocks.Read, row.measured.RowsRead, row.measured.ExecutionTime)
		}
		t.Logf("bloated claims:\n%s", table.String())
	}()
	// descents is the blocks of the index descents and the tables beside claims a read may take
	// beside its rows and its index pages.
	const descents = 64
	keyRows := func(r read) int64 {
		var rows int64
		for _, scan := range r.keys.Scans {
			rows += scan.Rows
		}
		return rows
	}
	// entriesFailures is each way statement breaks read's bound while its dead entries stand: a
	// scan outside its indexes, a sequential scan, or more than a block for each entry its keys hold.
	entriesFailures := func(r read, statement *pgplan.Statement) []string {
		return walkFailures(t, statement, r.indexes, r.entries+(r.blocksPerRow-1)*keyRows(r)+indexPages+descents)
	}
	// keysFailures is each way statement breaks read's bound once no dead entry stands under its
	// keys: more rows than its keys hold, a scan outside its indexes, or more blocks than its rows'.
	keysFailures := func(r read, statement *pgplan.Statement) []string {
		return append(pgplan.Breaches(t, statement, "claims", r.keys), walkFailures(t, statement, r.indexes, r.blocksPerRow*keyRows(r)+indexPages+descents)...)
	}

	// Stale.
	for _, r := range reads {
		for _, failure := range entriesFailures(r, measure("stale", r.name, r.call)) {
			t.Errorf("%s, stale: %s", r.name, failure)
		}
		today := measure("stale", r.name+", "+r.today, r.todayCall)
		if r.name == "RecordClaimsTx" {
			continue
		}
		if r.name == "IdlePods" {
			for _, measured := range today.Measured {
				if len(pgplan.SeqScans(t, measured.Plan, "claims")) == 0 {
					t.Errorf("main's IdlePods, stale, %s plan: plans no sequential scan of claims, so the stale state is not production's:\n%s",
						measured.Form, pgplan.Outline(t, measured.Plan))
				}
			}
		}
		if len(entriesFailures(r, today)) == 0 {
			t.Errorf("%s, stale: main's form passes the bound the read is held to, so that bound cannot fail", r.name)
		}
	}

	// Regrown: vacuumed and analyzed, the migration's alters, then the dead copies again.
	if err := snapshot.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{"vacuum (analyze) claims", "alter index claims_live set (deduplicate_items = off)",
		"alter index claims_issue set (deduplicate_items = off)"} {
		if _, err := held.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	seedDatabase(t, dsn, rounds(0)...)
	var dead int64
	if err := held.QueryRow(ctx, `select relpages, pg_relation_size('claims') / current_setting('block_size')::bigint,
		(select n_dead_tup from pg_stat_user_tables where relname = 'claims') from pg_class where relname = 'claims'`).Scan(&relpages, &heapPages, &dead); err != nil {
		t.Fatal(err)
	}
	t.Logf("regrown: pg_class counts %d pages of the heap's %d; %d dead rows", relpages, heapPages, dead)
	// Main's forms run before the new reads, whose plain index walks can mark the dead entries main's
	// would read.
	for _, r := range reads {
		today := measure("regrown", r.name+", "+r.today, r.todayCall)
		if r.name == "StepAgentClaims" && len(entriesFailures(r, today)) == 0 {
			t.Errorf("StepAgentClaims, regrown: main's form passes the bound the read is held to, so that bound cannot fail")
		}
	}
	for _, r := range reads {
		for _, failure := range entriesFailures(r, measure("regrown", r.name, r.call)) {
			t.Errorf("%s, regrown: %s", r.name, failure)
		}
	}

	// Vacuumed.
	if _, err := held.Exec(ctx, "vacuum (analyze) claims"); err != nil {
		t.Fatal(err)
	}
	if err := held.QueryRow(ctx, `select relpages, pg_relation_size('claims') / current_setting('block_size')::bigint
		from pg_class where relname = 'claims'`).Scan(&relpages, &heapPages); err != nil {
		t.Fatal(err)
	}
	t.Logf("vacuumed: pg_class counts %d pages of the heap's %d", relpages, heapPages)
	for _, r := range reads {
		for _, failure := range keysFailures(r, measure("vacuumed", r.name, r.call)) {
			t.Errorf("%s, vacuumed: %s", r.name, failure)
		}
		today := measure("vacuumed", r.name+", "+r.today, r.todayCall)
		if r.name == "StepAgentClaims" && len(keysFailures(r, today)) == 0 {
			t.Errorf("StepAgentClaims, vacuumed: main's form passes the bound the read is held to, so that bound cannot fail")
		}
	}
}
