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
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// bloatedClaimColumns are the columns the bloated seed writes of each claim.
const bloatedClaimColumns = `token, project, tree, issue, role, generation, session, session_file, state, failure,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by`

// bloatedVisible writes the claims INFRA's legion_infra.claims held on 2026-12-12: 18,642 claims of
// project infra on 3,729 issues of five roles each (INFRA-1 to INFRA-3729), those of each issue
// whose number ends in 00 to 17 live (3,415 claims; production counted 18,642 rows and a live
// share of about 18% on 2026-12-04), half of those suspended and the rest idle, working or
// launching (IdlePods' 342 candidates; production's read answered 336). The trees: INFRA-1 holds
// INFRA-1 to INFRA-800 (4,000 claims), then four trees of 300 issues, fifteen of 80 and the rest of
// 13. Each root and each issue whose number ends in 7 has an architect, so a tree holds the root's
// architect and its children's. Each failure is padded to 896 characters, so a page holds about
// six claims, as production's pg_class said, 18,099 rows in 2,624 pages, after the claims_reads
// migration rewrote the table. Then claims is analyzed, as that migration's last statement did.
var bloatedVisible = withoutAutovacuum + ";\n" + `insert into claims (` + bloatedClaimColumns + `)
select format('legion-infra-infra-%s-%s', i, role), 'infra', 'INFRA-' || root, 'INFRA-' || i, role, 1, 'ses-' || n, '',
	case when not live then 'retired' when i % 2 = 0 then 'suspended'
		else (array['idle', 'idle', 'idle', 'working', 'launching'])[n % 5 + 1] end,
	repeat(md5(n::text), 28), 0, 0, 0, 0, case when live and i % 2 = 0 then 'operator' else '' end
from generate_series(0, 18641) as n,
	lateral (select n / 5 + 1 as i) as a,
	lateral (select case when i <= 800 then 1
			when i <= 2000 then 801 + (i - 801) / 300 * 300
			when i <= 3200 then 2001 + (i - 2001) / 80 * 80
			else 3201 + (i - 3201) / 13 * 13 end as root,
		i % 100 < 18 as live) as b,
	lateral (select case when n % 5 = 0 and (i = root or i % 10 = 7) then 'architect'
		else (array['merger', 'planner', 'implementer', 'tester', 'reviewer'])[n % 5 + 1] end as role) as c;
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
select distinct issue, tree, 'INFRA', 'issue', 'implementing', 1, 'in_progress', lpad(substr(issue, 7), 8, '0'), 0 from claims;
analyze claims;
analyze issues`

const (
	// bloatedRounds is the rounds the dead rows are written in (bloatedRound).
	bloatedRounds = 20
	// bloatedCopies is the dead copies each live claim gets, each off its page: with the old version
	// each claim's own write leaves, claims_live holds fifteen entries for each live claim, as
	// production's held about fourteen (44,767 read a scan for 3,148 fetched, pg_stat_user_indexes
	// from 11:11:23Z to 11:16:23Z on 2026-12-12).
	bloatedCopies = 13
	// bloatedBulk is the dead rows of the key INFRA-0, which no read names, that make the heap 34
	// times the pages pg_class counts: production's was 159 times, 417,000 pages to 2,624.
	bloatedBulk = 1630000
)

// bloatedRound is round r (0 to bloatedRounds-1) of the dead rows: copy r+1 of each live claim
// where r is below bloatedCopies, and every bloatedRounds-th of bulk dead rows from r+1, in one
// insert whose rows are ordered by a digest of their tokens, so the copies stand apart among the
// bulk; then a write of each claim whose token falls in round r's bucket, which moves its live
// version off its page. So the live versions spread over the heap, which the vacuum then cannot
// truncate, as production's heap kept its 425,589 pages through the vacuum of 11:24Z to 11:31Z.
func bloatedRound(r, bulk int) string {
	var parts []string
	if r < bloatedCopies {
		parts = append(parts, fmt.Sprintf(`select format('%%s~%%s', token, %d), project, tree, issue, role, session, state, failure, suspended_by
		from claims where not retired and token not like '%%~%%' and issue <> 'INFRA-0'`, r+1))
	}
	if bulk > 0 {
		parts = append(parts, fmt.Sprintf(`select 'legion-infra-infra-0-bulk-' || n, 'infra', 'INFRA-0', 'INFRA-0', 'planner', '', 'retired', repeat(md5(n::text), 56), ''
		from generate_series(%d, %d, %d) as n`, r+1, bulk, bloatedRounds))
	}
	insert := ""
	if len(parts) > 0 {
		insert = `insert into claims (` + bloatedClaimColumns + `)
select token, project, tree, issue, role, 1, session, '', state, failure, 0, 0, 0, 0, suspended_by from (
	` + strings.Join(parts, "\n\tunion all\n\t") + `
) as dead (token, project, tree, issue, role, session, state, failure, suspended_by) order by md5(token);
`
	}
	return insert + fmt.Sprintf(`update claims set generation = generation + 1
	where token not like '%%~%%' and issue <> 'INFRA-0' and abs(hashtext(token)) %% %d = %d`, bloatedRounds, r)
}

// bloatedDelete deletes the dead rows' copies and bulk.
const bloatedDelete = `delete from claims where token like '%~%' or issue = 'INFRA-0'`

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
// (bloatedVisible), each beside main's form of it, through the states INFRA's table went through:
//
//   - Stale: before its vacuum of 2026-12-12T11:24Z. claims_live and claims_issue deduplicate their
//     entries, as they did before 20261212112335_claims_live_walks. pg_class counts the pages the
//     table had when it was analyzed, while its heap grew 35 times over with dead rows
//     (bloatedRound) that a snapshot held from before them keeps every scan from marking or
//     pruning, as production's scans did not mark them (claims_live returned 44,767 entries a scan
//     for 3,148 heap rows fetched). Each new read walks its indexes, at most one heap block for
//     each entry they hold. Main's IdlePods, the same statement without liveRead, scans the whole
//     heap: PostgreSQL 18 costs that scan at 118,021 against 119,235 for a bitmap of claims_live
//     on this seed, the choice production's parallel scan made. Main's StepAgentClaims reads every
//     entry of the tree in claims_tree, its retired claims and dead copies too.
//   - Regrown: the snapshot ends, `vacuum (analyze) claims` removes the dead rows and gives
//     pg_class the heap's true pages and live count, as production's vacuum did, and the heap keeps
//     its pages. Then the migration's alters turn deduplication off on claims_live and claims_issue,
//     rewriting nothing, and the dead copies grow back (bloatedRound with no bulk) while no vacuum
//     runs, as they grow back while autovacuum is starved. Main's forms run first: main's IdlePods
//     and main's RecordClaimsTx (liveRead with random_page_cost alone) read every dead entry and
//     mark none, and main's StepAgentClaims still walks claims_tree. IdlePods' and RecordClaimsTx's first walk
//     marks the dead entries it passes, and each walk after it reads no more rows than twice what
//     its keys hold (pgplan.Require): the old version of a claim the vacuum left in a posting list
//     the alter did not rewrite, beside live entries, dies once and cannot be marked, while each
//     version after it has an entry of its own. StepAgentClaims reads at most a block for each
//     entry its keys hold.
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
alter index claims_issue set (deduplicate_items = on)`, bloatedVisible)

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
		for r := range bloatedRounds {
			all = append(all, bloatedRound(r, bulk))
		}
		return append(all, bloatedDelete)
	}
	seedDatabase(t, dsn, rounds(bloatedBulk)...)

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
	entriesOf := func(claims int64) int64 { return claims * (bloatedCopies + 2) }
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
		// marks is whether its walks are plain index scans whatever the statistics (liveRead), whose
		// first walk marks the dead entries it passes.
		marks bool
	}
	reads := []read{
		{
			name: "IdlePods", today: "main's form, without liveRead",
			call:      func() error { _, err := st.IdlePods(ctx, "infra"); return err },
			todayCall: sendAlone(todayIdlePods, nil, "infra"),
			indexes:   []string{"claims_live"},
			keys:      pgplan.Bound{Scans: []pgplan.Scan{{Index: "claims_live", Key: []string{"project"}, Rows: live}}},
			entries:   entriesOf(live), blocksPerRow: 1, marks: true,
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
			entries: entriesOf(live + recordIssueClaims), blocksPerRow: 3, marks: true,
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
	// keys but those of perRow: more rows than perRow times what its keys hold, a scan outside its
	// indexes, or more blocks than its rows'.
	keysFailures := func(r read, perRow int64, statement *pgplan.Statement) []string {
		keys := pgplan.Bound{Scans: slices.Clone(r.keys.Scans)}
		for i := range keys.Scans {
			keys.Scans[i].Rows *= perRow
		}
		return append(pgplan.Breaches(t, statement, "claims", keys), walkFailures(t, statement, r.indexes, r.blocksPerRow*perRow*keyRows(r)+indexPages+descents)...)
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
	// Main's forms run before any new read, whose walks mark the dead entries main's would read.
	for _, r := range reads {
		if len(keysFailures(r, 1, measure("regrown", r.name+", "+r.today, r.todayCall))) == 0 {
			t.Errorf("%s, regrown: main's form passes the bound the read is held to, so that bound cannot fail", r.name)
		}
	}
	for _, r := range reads {
		if !r.marks {
			for _, failure := range entriesFailures(r, measure("regrown", r.name, r.call)) {
				t.Errorf("%s, regrown: %s", r.name, failure)
			}
			continue
		}
		measure("regrown", r.name+", first walk", r.call)
		for _, failure := range keysFailures(r, 2, measure("regrown", r.name, r.call)) {
			t.Errorf("%s, regrown, after its first walk: %s", r.name, failure)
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
		for _, failure := range keysFailures(r, 1, measure("vacuumed", r.name, r.call)) {
			t.Errorf("%s, vacuumed: %s", r.name, failure)
		}
		today := measure("vacuumed", r.name+", "+r.today, r.todayCall)
		if r.name == "StepAgentClaims" && len(keysFailures(r, 1, today)) == 0 {
			t.Errorf("StepAgentClaims, vacuumed: main's form passes the bound the read is held to, so that bound cannot fail")
		}
	}
}
