package store

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/testpg/claimseed"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// measuredPair is one line of claims-measured.txt.
type measuredPair struct {
	kind, now, main, identifiers string
}

func readMeasuredPairs(t *testing.T) []measuredPair {
	t.Helper()
	file, err := os.Open("testdata/claims-measured.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	pairs, err := parseMeasuredPairs(file)
	if err != nil {
		t.Fatal(err)
	}
	return pairs
}

func parseMeasuredPairs(input io.Reader) ([]measuredPair, error) {
	var pairs []measuredPair
	scanner := bufio.NewScanner(input)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 3 || !slices.Contains([]string{"problem", "changed", "moved"}, fields[0]) {
			return nil, fmt.Errorf("claims-measured.txt's line %q is not `problem|changed|moved<TAB>now<TAB>main[<TAB>identifiers]`", line)
		}
		pair := measuredPair{kind: fields[0], now: fields[1], main: fields[2]}
		if len(fields) > 3 {
			pair.identifiers = fields[3]
		}
		pairs = append(pairs, pair)
	}
	return pairs, scanner.Err()
}

// readStatementTexts reads the historical fixture, which holds one line per SQL text.
func readStatementTexts(t *testing.T, path string) map[string][]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string][]string{}
	for line := range strings.SplitSeq(strings.TrimRight(string(raw), "\n"), "\n") {
		key, text, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatalf("the line %q of %s holds no tab", line, path)
		}
		texts[key] = append(texts[key], text)
	}
	return texts
}

// changedStatement is whether this change writes the texts of the statement a pair measures: a
// changed pair's, or StepAgentClaims', a problem pair whose texts this change writes. Only such a
// statement has a cost bar against the merge base, and it must send a text the merge base's texts
// of it lack.
func changedStatement(pair measuredPair) bool {
	return pair.kind == "changed" || pair.now == "internal/record Postgres.StepAgentClaims 1"
}

// statementOrder is the order a statement's key names in its last field: its place, from 1, among
// the statements of claims its function sends, as the inventory counts them.
func statementOrder(key string) (int, error) {
	order, err := strconv.Atoi(key[strings.LastIndexByte(key, ' ')+1:])
	if err != nil || order < 1 {
		return 0, fmt.Errorf("the key %q names no order of a statement", key)
	}
	return order, nil
}

var unreadHistoricalSQL = regexp.MustCompile(`\{[^{}]*[^{}0-9,][^{}]*\}`)

// historicalTextMatches compares a sent statement with a historical fixture. Braced
// labels in that fixture represent parts the historical extraction could not read.
func historicalTextMatches(text, sent string) bool {
	var pattern strings.Builder
	pattern.WriteString("^")
	last := 0
	for _, at := range unreadHistoricalSQL.FindAllStringIndex(text, -1) {
		pattern.WriteString(regexp.QuoteMeta(text[last:at[0]]))
		pattern.WriteString(".*?")
		last = at[1]
	}
	pattern.WriteString(regexp.QuoteMeta(text[last:]))
	pattern.WriteString("$")
	return regexp.MustCompile(pattern.String()).MatchString(flattenHistoricalSQL(sent))
}

// flattenHistoricalSQL removes line comments outside quoted text before collapsing whitespace.
func flattenHistoricalSQL(text string) string {
	var kept strings.Builder
	var quote byte
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quote != 0 {
			kept.WriteByte(c)
			if c == quote {
				if i+1 < len(text) && text[i+1] == quote {
					i++
					kept.WriteByte(text[i])
				} else {
					quote = 0
				}
			}
		} else if c == '\'' || c == '"' {
			quote = c
			kept.WriteByte(c)
		} else if c == '-' && i+1 < len(text) && text[i+1] == '-' {
			for i < len(text) && text[i] != '\n' {
				i++
			}
			if i < len(text) {
				kept.WriteByte('\n')
			}
		} else {
			kept.WriteByte(c)
		}
	}
	return strings.Join(strings.Fields(kept.String()), " ")
}

func TestHistoricalStatementMatching(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		historical string
		sent       string
		want       bool
	}{
		{"select * from claims where token = $1", "select *\nfrom claims where token = $1", true},
		{"select * from claims where token = $1", "select * from claims", false},
		{"select * from claims {filter}", "select * from claims where token = $1", true},
		{"select '{2,4}' from claims", "select '{2,5}' from claims", false},
		{"select token from claims where token = $1", "select token -- the claim\nfrom claims -- filter by token\nwhere token = $1", true},
		{"select token from claims", "select token from claims -- trailing comment", true},
		{"select token from claims where token = $1", "select token from claims -- where token = $1", false},
		{"select '--' from claims", "select '--' from claims -- comment", true},
		{"select '--' from claims", "select 'different' from claims", false},
		{"select 'it''s -- kept' from claims", "select 'it''s -- kept' from claims -- comment", true},
		{`select "a""--b" from claims`, "select \"a\"\"--b\" from claims -- comment", true},
		{"select * from claims {filter}", "select * from claims -- comment\nwhere token = $1", true},
		{"select * from claims {filter} returning token", "select * from claims -- returning token", false},
	} {
		if got := historicalTextMatches(tc.historical, tc.sent); got != tc.want {
			t.Errorf("matching %q to %q = %v, want %v", tc.historical, tc.sent, got, tc.want)
		}
	}
}

func TestTheMeasuredPairReaderAcceptsMovedReads(t *testing.T) {
	t.Parallel()
	pairs, err := parseMeasuredPairs(strings.NewReader("# pairs\n\nmoved\tnow\tbase\nproblem\tread\told\tQuery Insights 145\nchanged\tnew\tprevious\n"))
	want := []measuredPair{{kind: "moved", now: "now", main: "base"}, {kind: "problem", now: "read", main: "old", identifiers: "Query Insights 145"}, {kind: "changed", now: "new", main: "previous"}}
	if err != nil || !slices.Equal(pairs, want) {
		t.Fatalf("read pairs = %v, %v; want %v, nil", pairs, err, want)
	}
	for _, input := range []string{"unknown\tnow\tbase", "problem\tnow"} {
		if pairs, err := parseMeasuredPairs(strings.NewReader(input)); err == nil {
			t.Errorf("read %q = %v, nil; want an error", input, pairs)
		}
	}
}

// measuredSeed writes ten times production's claims of project alpha: 141,000 claims, 25,200 of
// them live (5,040 issues of five roles each, ALPHA-1 to ALPHA-5040) and 115,800 retired (23,160
// closed issues, ALPHA-10001 to ALPHA-33160), under 26 trees (roots ALPHA-1, ALPHA-201, …,
// ALPHA-5001), each holding about 200 live issues and 890 closed ones, as a production tree holds
// the retired claims of its closed children; a pending delivery for about every fifth live claim,
// the issues rows of the live issues, 50 slots, and each claim's failure padded with 256 characters
<<<<<<< ours
// of digests, so the rows
// take about the room production's whole-table read of claims took, 14,052 rows in 6,399 shared
// blocks (a reference for the workload, not a measure of a row's width).
||||||| base
// the issues rows of the live issues, 50 slots, a pause pod hold over each issue holding a slot
// (measuredSeedHolds), and each claim's failure padded with 256 characters of digests, so the rows
// take about the room production's whole-table read of claims took, 14,052 rows in 6,399 shared
// blocks (a reference for the workload, not a measure of a row's width).
=======
// of digests, so the rows take about the room production's whole-table read of claims took,
// 14,052 rows in 6,399 shared blocks (a reference for the workload, not a measure of a row's width).
>>>>>>> theirs
const measuredSeed = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation)
select format('legion-alpha-alpha-%s-%s', i, r.role), 'alpha', 'ALPHA-' || ((i - 1) / 200 * 200 + 1), 'ALPHA-' || i, r.role, 1,
	'ses-l' || n, '', (array['working', 'idle', 'suspended', 'launching', 'ready'])[n % 5 + 1],
	md5(n::text) || md5(n::text || 'a') || md5(n::text || 'b') || md5(n::text || 'c') || md5(n::text || 'd') ||
	md5(n::text || 'e') || md5(n::text || 'f') || md5(n::text || 'g'), 0, 0, 0, 0, 1
from generate_series(0, 25199) as n,
	lateral (select n / 5 + 1 as i, (array['architect', 'planner', 'implementer', 'tester', 'reviewer'])[n % 5 + 1] as role) as r;
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation)
select format('legion-alpha-alpha-%s-%s', i, r.role), 'alpha', 'ALPHA-' || ((i - 10001) % 26 * 200 + 1), 'ALPHA-' || i, r.role, 1,
	'ses-r' || n, '', 'retired',
	md5(n::text) || md5(n::text || 'a') || md5(n::text || 'b') || md5(n::text || 'c') || md5(n::text || 'd') ||
	md5(n::text || 'e') || md5(n::text || 'f') || md5(n::text || 'g'), 0, 0, 0, 0, 1
from generate_series(0, 115799) as n,
	lateral (select n / 5 + 10001 as i, (array['architect', 'planner', 'implementer', 'tester', 'reviewer'])[n % 5 + 1] as role) as r;
` + measuredSeedRest

// measuredSpreadSeed writes measuredSeed's rows, its claims in one statement ordered by each claim's
// place within its own kind, (n + 0.5) / 25200 for the nth live claim and (n + 0.5) / 115800 for
// the nth retired one, so four or five retired claims stand between two live ones and, once the
// pages keep the room the test leaves them (fillfactor 70), every page of claims holds a live
// claim: the table PostgreSQL's cost model supposes when it plans a read of the live claims, on
// which a read through claims_live saves least.
const measuredSpreadSeed = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation)
select token, project, tree, issue, role, generation, session, session_file, state,
	failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation
from (
	select format('legion-alpha-alpha-%s-%s', i, r.role), 'alpha', 'ALPHA-' || ((i - 1) / 200 * 200 + 1), 'ALPHA-' || i, r.role, 1,
		'ses-l' || n, '', (array['working', 'idle', 'suspended', 'launching', 'ready'])[n % 5 + 1],
		md5(n::text) || md5(n::text || 'a') || md5(n::text || 'b') || md5(n::text || 'c') || md5(n::text || 'd') ||
		md5(n::text || 'e') || md5(n::text || 'f') || md5(n::text || 'g'), 0, 0, 0, 0, 1, (n + 0.5) / 25200
	from generate_series(0, 25199) as n,
		lateral (select n / 5 + 1 as i, (array['architect', 'planner', 'implementer', 'tester', 'reviewer'])[n % 5 + 1] as role) as r
	union all
	select format('legion-alpha-alpha-%s-%s', i, r.role), 'alpha', 'ALPHA-' || ((i - 10001) % 26 * 200 + 1), 'ALPHA-' || i, r.role, 1,
		'ses-r' || n, '', 'retired',
		md5(n::text) || md5(n::text || 'a') || md5(n::text || 'b') || md5(n::text || 'c') || md5(n::text || 'd') ||
		md5(n::text || 'e') || md5(n::text || 'f') || md5(n::text || 'g'), 0, 0, 0, 0, 1, (n + 0.5) / 115800
	from generate_series(0, 115799) as n,
		lateral (select n / 5 + 10001 as i, (array['architect', 'planner', 'implementer', 'tester', 'reviewer'])[n % 5 + 1] as role) as r
) as seeded (token, project, tree, issue, role, generation, session, session_file, state,
	failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, place)
order by place;
` + measuredSeedRest

// measuredSeedRest is what both seeds write beside their claims: a pending delivery for about every
// fifth live claim, the issues rows of the live issues and 50 slots; then it analyzes the database.
const measuredSeedRest = `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at)
select token, 'delivery-' || token, 'a task', now() from claims where state <> 'retired' and right(md5(token), 1) in ('0', '1', '2');
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
select 'ALPHA-' || i, 'ALPHA-' || ((i - 1) / 200 * 200 + 1), 'ALPHA', 'issue ' || i, 'implementing', 1, 'in_progress', lpad(i::text, 8, '0'), 0
from generate_series(1, 5040) as i;
insert into slots (issue, index, admitted_at) select 'ALPHA-' || i, i, now() from generate_series(1, 50) as i;
analyze`

// measuredRow is one pair as the run measured it.
type measuredRow struct {
	pair      measuredPair
	main, now pgplan.Measurement
	noWorkers bool
}

// returnedRows is the rows a measured statement returned: its plan root's rows over its loops.
func returnedRows(t *testing.T, plan json.RawMessage) int64 {
	t.Helper()
	root := pgplan.Nodes(t, plan)[0]
	return int64(root.Rows * root.Loops)
}

// placeholderNumber matches a parameter of a statement's text.
var placeholderNumber = regexp.MustCompile(`\$(\d+)`)

// parameters is the highest parameter number sql names.
func parameters(sql string) int {
	most := 0
	for _, match := range placeholderNumber.FindAllStringSubmatch(sql, -1) {
		if n, err := strconv.Atoi(match[1]); err == nil && n > most {
			most = n
		}
	}
	return most
}

// claimsAtMeasurementBase applies the merge base's migrations in version order, including
// claims_reads, and builds no online index. beforeClaimsReadIndexes instead serves the tests
// of claims_reads itself, whose starting schema predates the measurement's merge base.
func claimsAtMeasurementBase(t *testing.T) (string, *Store) {
	t.Helper()
	ctx := context.Background()
	dsn := emptyDatabase(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range all {
		if migration.Version != claimsWithoutDeduplicationVersion {
			if _, err := st.apply(ctx, migration); err != nil {
				t.Fatalf("apply base migration %s: %v", migration.Name, err)
			}
		}
	}
	return dsn, st
}

func measurementMigration(t *testing.T) migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool {
		return migration.Version == claimsWithoutDeduplicationVersion
	})
	if at < 0 {
		t.Fatalf("no embedded migration has version %d", claimsWithoutDeduplicationVersion)
	}
	return all[at]
}

func TestTheMeasuredSchemasKeepTheBaseAndHeadSeparate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, st := claimsAtMeasurementBase(t)
	check := func(name string, wantMigration, wantIndex bool) {
		t.Helper()
		var baseMigration, migration, index bool
		if err := st.pool.QueryRow(ctx, `select
			exists(select 1 from schema_version where version = $1),
			exists(select 1 from schema_version where version = $2),
			exists(select 1 from pg_index where indexrelid = to_regclass('claims_architect') and indisvalid and indisready and indislive)`,
			int64(claimsReadsVersion), int64(claimsWithoutDeduplicationVersion)).Scan(&baseMigration, &migration, &index); err != nil {
			t.Fatal(err)
		}
		if !baseMigration || migration != wantMigration || index != wantIndex {
			t.Errorf("%s: claims_reads=%t, claims_without_deduplication=%t, online index valid=%t; want true, %t, %t",
				name, baseMigration, migration, index, wantMigration, wantIndex)
		}
	}
	check("merge base", false, false)
	if ran, err := st.apply(ctx, measurementMigration(t)); err != nil || !ran {
		t.Fatalf("apply claims_without_deduplication alone: ran=%t, err=%v", ran, err)
	}
	check("migration only", true, false)
	migrateClaimsAtHead(t, st)
	check("head", true, true)
}

// seededClaimsAtBase builds the merge base's schema: every embedded migration but
// claims_without_deduplication, with no online index. It holds seed, and answers its database,
// store and claim counts. Full statistics of failure sample every row, so both file copies plan
// from the same statistics rather than two random samples. Autovacuum is off on every user
// table and its TOAST table, so neither visibility maps nor statistics move during measurement.
func seededClaimsAtBase(t *testing.T, seed string) (string, *Store, [2]int) {
	t.Helper()
	ctx := context.Background()
	dsn, st := claimsAtMeasurementBase(t)
	if _, err := st.pool.Exec(ctx, seed); err != nil {
		t.Fatalf("seed ten times production's claims: %v", err)
	}
	for _, statement := range []string{claimseed.WithoutAutovacuum, "alter table claims set (fillfactor = 70)", "vacuum full claims",
		"alter table claims alter column failure set statistics 1000", "analyze claims"} {
		if _, err := st.pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var counts [2]int
	if err := st.pool.QueryRow(ctx, "select count(*), count(*) filter (where state <> 'retired') from claims").Scan(&counts[0], &counts[1]); err != nil {
		t.Fatal(err)
	}
	if counts[0] < 141000 || counts[1] < 25200 {
		t.Fatalf("the seed holds %d claims, %d of them live; want at least 141,000 and 25,200", counts[0], counts[1])
	}
	return dsn, st, counts
}

// claimsPages is the heap pages of claims in st's database, read through st's own pool, which no
// meter records.
func claimsPages(t *testing.T, st *Store) int64 {
	t.Helper()
	var pages int64
	if err := st.pool.QueryRow(context.Background(), "select pg_relation_size('claims') / current_setting('block_size')::bigint").Scan(&pages); err != nil {
		t.Fatalf("read the pages of claims: %v", err)
	}
	return pages
}

// liveReads are the reads of the project's live claims this change measures on both seeds, each by
// its inventory line: IdlePods, which it moved into storetext.LiveRead's planner setting, and
// LiveClaimsTx and RecordClaimsTx, which plan with storetext.LiveReadPageCost at the merge base too.
var liveReads = []string{"internal/store Store.IdlePods 1", "internal/store Store.LiveClaimsTx 1", "internal/store Store.RecordClaimsTx 1"}

// recentClaimIssues is the inventory line of RecentClaimIssues, the one measured read that plans
// with its caller's planner setting and reads claims through claims_issue_lifecycle.
const recentClaimIssues = "internal/record Postgres.RecentClaimIssues 1"

// shownReads are the reads of the shown claims, each by its inventory line, whose texts this
// change leaves alone. ShownClaimsTx and recordedNames scope storetext.LiveReadPageCost to their
// own statement, and RecentClaimIssues uses its caller's planner setting. On the first seed each
// reads claims through its index and none scans claims sequentially (requireThroughClaimsLive),
// and recordedNames and RecentClaimIssues read no more than their pins (shownReadPins).
// RecentClaimIssues reads through its index on the second seed too.
var shownReads = []string{"internal/store Store.ShownClaimsTx 1", "internal/store recordedNames 1", recentClaimIssues}

// shownReadPins is the most shared blocks a call recordedNames and RecentClaimIssues may read in
// each plan form on the first seed. The owner accepted them as the measured numbers: at main
// c88a0f6d each read 44 blocks more than at main b1706c03 (19,295 and 20,136), while the
// ten-times heap of claims held 20,143 pages, as it does at the merge base.
var shownReadPins = map[string]int64{
	"internal/store recordedNames 1": 19339,
	recentClaimIssues:                20180,
}

// liveReadCalls is a call of each of liveReads and shownReads through st, by its inventory line, on
// the seeds' project, alpha. LiveClaimsTx's statement is sent through LiveClaims, the read the
// minute sweeps and the pod update request make, which runs LiveClaimsTx in a read-only transaction
// of its own, and ShownClaimsTx's through ShownClaims, which does the same.
func liveReadCalls(ctx context.Context, st *Store) map[string]func() error {
	tx := func(body func(ctx context.Context, tx pgx.Tx) error) func() error {
		return func() error { return Transact(ctx, st.pool, body) }
	}
	return map[string]func() error{
		"internal/store Store.IdlePods 1":     func() error { _, err := st.IdlePods(ctx, "alpha"); return err },
		"internal/store Store.LiveClaimsTx 1": func() error { _, err := st.LiveClaims(ctx, "alpha"); return err },
		"internal/store Store.RecordClaimsTx 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := st.RecordClaimsTx(ctx, tx, "alpha", "ALPHA", time.Now().UTC(), []string{"ALPHA-7", "ALPHA-1"})
			return err
		}),
		"internal/store Store.ShownClaimsTx 1": func() error {
			_, err := st.ShownClaims(ctx, "alpha", "ALPHA", time.Now().UTC())
			return err
		},
		"internal/store recordedNames 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, _, _, err := recordedNames(ctx, tx, "alpha", "ALPHA", time.Now().UTC())
			return err
		}),
		recentClaimIssues: tx(func(ctx context.Context, tx pgx.Tx) error {
			now := time.Now().UTC()
			_, err := record.NewStore().RecentClaimIssues(ctx, tx, "ALPHA", now.Add(-time.Hour), now)
			return err
		}),
	}
}

// requireThroughClaimsLive fails t unless each plan form of statement, the read key sent on seed,
// reads claims through its index (an index scan of claims using it) and scans no claim
// sequentially, naming the read and the form. The index is claims_live, and for RecentClaimIssues,
// which reads live and retired claims by issue, claims_issue_lifecycle.
func requireThroughClaimsLive(t *testing.T, key, seed string, statement *pgplan.Statement) {
	t.Helper()
	index := "claims_live"
	if key == recentClaimIssues {
		index = "claims_issue_lifecycle"
	}
	for _, measured := range statement.Measured {
		through := slices.ContainsFunc(pgplan.IndexScans(t, measured.Plan, "claims"), func(scan pgplan.Node) bool { return scan.Index == index })
		if sequential := pgplan.SeqScans(t, measured.Plan, "claims"); !through || len(sequential) > 0 {
			t.Errorf("%s, %s plan on %s: reads claims through %s %t and scans claims sequentially %d times, want %s and no sequential scan:\n%s",
				key, measured.Form, seed, index, through, len(sequential), index, pgplan.Outline(t, measured.Plan))
		}
	}
}

type spreadSeed struct {
	counts                                        [2]int
	tablePages, claimPages, livePages, indexPages int64
	revisits, walkPages, walkRevisits             int64
	rows                                          []liveReadRow
}

type liveReadRow struct {
	key         string
	control     bool
	read, alone relationExecution
}

type relationAccess struct {
	table, owner              string
	index, user               bool
	blocks, returned, fetched int64
}

type relationExecution struct {
	pgplan.Measurement
	relations map[string]relationAccess
	tables    int
}

// The views list TOAST tables and their indexes themselves. Count each relation's own heap or
// index blocks, not the parent table's repeated toast_blks and tidx_blks columns as well.
const measuredRelationSQL = `with relations as (
	select io.schemaname::text as schema, io.relname::text as name, io.relid as table_oid,
		io.relname::text as table_name, false as is_index,
		coalesce(io.heap_blks_hit, 0) + coalesce(io.heap_blks_read, 0) as blocks,
		s.seq_tup_read as returned, coalesce(s.idx_tup_fetch, 0) as fetched
	from pg_statio_all_tables io join pg_stat_all_tables s using (relid)
	union all
	select io.schemaname::text, io.indexrelname::text, io.relid, io.relname::text, true,
		coalesce(io.idx_blks_hit, 0) + coalesce(io.idx_blks_read, 0), s.idx_tup_read, s.idx_tup_fetch
	from pg_statio_all_indexes io join pg_stat_all_indexes s using (relid, indexrelid))
select r.schema || '.' || r.name, r.schema || '.' || r.table_name,
	coalesce(pn.nspname || '.' || parent.relname, r.schema || '.' || r.table_name),
	r.is_index, coalesce(pn.nspname::text, r.schema) !~ '^pg_' and coalesce(pn.nspname::text, r.schema) <> 'information_schema',
	r.blocks, r.returned, r.fetched
from relations r
left join pg_class parent on parent.reltoastrelid = r.table_oid
left join pg_namespace pn on pn.oid = parent.relnamespace`

type measuredRelationMeter struct {
	execute, sampling *pgx.Conn
	sequence          int
}

func newMeasuredRelationMeter(t *testing.T, config *pgx.ConnConfig) *measuredRelationMeter {
	t.Helper()
	ctx := context.Background()
	connect := func() *pgx.Conn {
		copy := config.Copy()
		copy.Tracer = nil
		conn, err := pgx.ConnectConfig(ctx, copy)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close(context.Background()) })
		return conn
	}
	meter := &measuredRelationMeter{execute: connect(), sampling: connect()}
	if _, err := meter.sampling.Exec(ctx, "set track_counts = off", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("the relation sampler requires SET track_counts = off: %v", err)
	}
	var tracking string
	if err := meter.execute.QueryRow(ctx, "show track_counts", pgx.QueryExecModeSimpleProtocol).Scan(&tracking); err != nil || tracking != "on" {
		t.Fatalf("the executing connection has track_counts %q, %v; want on", tracking, err)
	}
	return meter
}

func (meter *measuredRelationMeter) sample(t *testing.T) map[string]relationAccess {
	t.Helper()
	ctx := context.Background()
	if _, err := meter.sampling.Exec(ctx, "select pg_stat_clear_snapshot()", pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	rows, err := meter.sampling.Query(ctx, measuredRelationSQL, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	sample := map[string]relationAccess{}
	for rows.Next() {
		var name string
		var access relationAccess
		if err := rows.Scan(&name, &access.table, &access.owner, &access.index, &access.user, &access.blocks, &access.returned, &access.fetched); err != nil {
			t.Fatal(err)
		}
		sample[name] = access
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return sample
}

func measuredRelationDelta(first, last map[string]relationAccess) map[string]relationAccess {
	delta := maps.Clone(last)
	for name, after := range delta {
		before := first[name]
		after.blocks -= before.blocks
		after.returned -= before.returned
		after.fetched -= before.fetched
		delta[name] = after
	}
	return delta
}

func movingMeasuredRelations(delta map[string]relationAccess) []string {
	var moved []string
	for _, name := range slices.Sorted(maps.Keys(delta)) {
		access := delta[name]
		if access.blocks != 0 || access.returned != 0 || access.fetched != 0 {
			moved = append(moved, fmt.Sprintf("%s: blocks=%d, returned=%d, fetched=%d", name, access.blocks, access.returned, access.fetched))
		}
	}
	return moved
}

// Node buffer counts already include parallel workers. Subtract each child's inclusive count
// exactly once; adding the per-worker detail would count its buffers twice.
func measuredPlanTables(t *testing.T, plan json.RawMessage) map[string]int64 {
	t.Helper()
	nodes := pgplan.Nodes(t, plan)
	own := make([]int64, len(nodes))
	for i, node := range nodes {
		blocks := int64(node.SharedHitBlocks + node.SharedReadBlocks)
		own[i] += blocks
		if node.Parent >= 0 {
			own[node.Parent] -= blocks
		}
	}
	tables := map[string]int64{}
	for i, node := range nodes {
		if node.Relation != "" {
			tables[node.Relation] += own[i]
		}
	}
	return tables
}

func measuredPlanFailures(t *testing.T, execution relationExecution) ([]string, int) {
	t.Helper()
	actual := map[string]int64{}
	for _, access := range execution.relations {
		if access.user {
			actual[access.owner] += access.blocks
		}
	}
	planned := measuredPlanTables(t, execution.Plan)
	var failures []string
	for _, table := range slices.Sorted(maps.Keys(actual)) {
		_, name, _ := strings.Cut(table, ".")
		if blocks := planned[name]; actual[table] != blocks {
			failures = append(failures, fmt.Sprintf("%s counters report %d blocks (heap, TOAST and indexes), its plan nodes less their children report %d",
				table, actual[table], blocks))
		}
	}
	return failures, len(actual)
}

// The prepared custom form has typed literals, as pgplan's Custom does, so both forms execute
// cached plans. force_custom_plan on a parameterized statement would plan again inside the
// measured interval and could probe an index's ends.
func (meter *measuredRelationMeter) measure(t *testing.T, label string, statement *pgplan.Statement, form pgplan.Form, setting, control bool) relationExecution {
	t.Helper()
	ctx := context.Background()
	simple := pgx.QueryExecModeSimpleProtocol
	meter.sequence++
	name := "claims_relation_" + strconv.Itoa(meter.sequence)
	settings := func(tx pgx.Tx) {
		t.Helper()
		if setting {
			if _, err := tx.Exec(ctx, "set local random_page_cost = "+storetext.LiveReadPageCost, simple); err != nil {
				t.Fatal(err)
			}
		}
		if control {
			if _, err := tx.Exec(ctx, "set local enable_bitmapscan = off; set local enable_seqscan = off", simple); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_generic_plan", simple); err != nil {
			t.Fatal(err)
		}
	}
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := meter.execute.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		settings(tx)
		return tx
	}
	flushAndCommit := func(tx pgx.Tx) {
		t.Helper()
		if _, err := tx.Exec(ctx, "select pg_stat_force_next_flush()", simple); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	warm := begin()
	defer warm.Rollback(ctx)
	if _, err := warm.Exec(ctx, "prepare "+name+" as "+statement.SQL, simple); err != nil {
		t.Fatalf("%s, %s prepare: %v", label, form, err)
	}
	prepared := []string{name}
	defer func() {
		for _, name := range prepared {
			if _, err := meter.execute.Exec(ctx, "deallocate "+name, simple); err != nil {
				t.Errorf("deallocate %s: %v", name, err)
			}
		}
	}()
	var types []string
	if err := warm.QueryRow(ctx, "select parameter_types::text[] from pg_prepared_statements where name = $1", name).Scan(&types); err != nil {
		t.Fatal(err)
	}
	if len(types) != len(statement.Args) {
		t.Fatalf("%s takes %d parameters, has %d arguments", label, len(types), len(statement.Args))
	}
	literals := make([]string, len(types))
	for i, typ := range types {
		var quoted string
		if err := warm.QueryRow(ctx, "select quote_nullable($1::"+typ+")", statement.Args[i]).Scan(&quoted); err != nil {
			t.Fatal(err)
		}
		literals[i] = quoted + "::" + typ
	}
	execute := "execute " + name
	if len(literals) > 0 {
		execute += "(" + strings.Join(literals, ", ") + ")"
	}
	if form == pgplan.Custom {
		custom := name + "_custom"
		sql := placeholderNumber.ReplaceAllStringFunc(statement.SQL, func(parameter string) string {
			n, _ := strconv.Atoi(parameter[1:])
			return literals[n-1]
		})
		if _, err := warm.Exec(ctx, "prepare "+custom+" as "+sql, simple); err != nil {
			t.Fatal(err)
		}
		prepared = append(prepared, custom)
		execute = "execute " + custom
	}
	if _, err := warm.Exec(ctx, "explain (format json) "+execute, simple); err != nil {
		t.Fatal(err)
	}
	if _, err := warm.Exec(ctx, execute, simple); err != nil {
		t.Fatal(err)
	}
	flushAndCommit(warm)
	if _, err := meter.sampling.Exec(ctx, "select pg_stat_clear_snapshot()", simple); err != nil {
		t.Fatal(err)
	}
	backends, err := meter.sampling.Query(ctx, `select pid::text || ' ' || backend_type from pg_stat_activity
		where datid = (select oid from pg_database where datname = current_database()) and pid <> pg_backend_pid() and pid <> $1`,
		int32(meter.execute.PgConn().PID()))
	if err != nil {
		t.Fatal(err)
	}
	others, err := pgx.CollectRows(backends, pgx.RowTo[string])
	if err != nil || len(others) != 0 {
		t.Fatalf("%s, %s: other database backends at the first sample: %v (%v)", label, form, others, err)
	}
	first, second := meter.sample(t), meter.sample(t)
	if moved := movingMeasuredRelations(measuredRelationDelta(first, second)); len(moved) != 0 {
		t.Fatalf("%s, %s: the null interval moved relations: %s", label, form, strings.Join(moved, "; "))
	}
	measured := begin()
	defer measured.Rollback(ctx)
	var raw []byte
	if err := measured.QueryRow(ctx, "explain (analyze, buffers, format json) "+execute, simple).Scan(&raw); err != nil {
		t.Fatalf("%s, %s explain analyze: %v", label, form, err)
	}
	flushAndCommit(measured)
	last := meter.sample(t)
	execution := relationExecution{relations: measuredRelationDelta(second, last)}
	execution.Form = form
	var top []struct {
		Plan json.RawMessage `json:"Plan"`
		Time float64         `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &top); err != nil || len(top) != 1 {
		t.Fatalf("decode %s, %s (%v): %s", label, form, err, raw)
	}
	execution.Plan, execution.ExecutionTime = top[0].Plan, top[0].Time
	for _, node := range pgplan.ParallelNodes(t, execution.Plan) {
		execution.Workers += int64(node.WorkersLaunched)
	}
	for name, access := range execution.relations {
		if access.blocks < 0 || access.returned < 0 || access.fetched < 0 {
			t.Fatalf("%s, %s: counters went backwards for %s: %+v", label, form, name, access)
		}
		if access.table == "public.claims" {
			execution.RowsRead += access.returned
			// The table's counter already includes its indexes' heap fetches.
			if !access.index {
				execution.HeapRowsFetched += access.fetched
			}
		}
	}
	failures, tables := measuredPlanFailures(t, execution)
	execution.tables = tables
	for _, failure := range failures {
		t.Errorf("%s, %s: %s\n%s", label, form, failure, pgplan.Outline(t, execution.Plan))
	}
	t.Logf("%s, %s, setting=%t, control=%t: only executor %d and sampler %d; null interval unchanged across %d relations; %d user tables compared with worker-inclusive plan nodes",
		label, form, setting, control, meter.execute.PgConn().PID(), meter.sampling.PgConn().PID(), len(first), tables)
	return execution
}

func spreadFailures(t *testing.T, read, alone relationExecution, seed spreadSeed) []string {
	t.Helper()
	var failures []string
	heap, baseHeap := read.relations["public.claims"].blocks, alone.relations["public.claims"].blocks
	if heap > baseHeap+seed.revisits {
		failures = append(failures, fmt.Sprintf("heap of claims: %d blocks exceeds alone's %d plus %d revisits", heap, baseHeap, seed.revisits))
	}
	var indexes, baseIndexes int64
	for name, access := range read.relations {
		if access.index && access.table == "public.claims" {
			indexes += access.blocks
		} else if name != "public.claims" && access.blocks > alone.relations[name].blocks {
			failures = append(failures, fmt.Sprintf("relation %s: %d blocks exceeds alone's %d", name, access.blocks, alone.relations[name].blocks))
		}
	}
	for _, access := range alone.relations {
		if access.index && access.table == "public.claims" {
			baseIndexes += access.blocks
		}
	}
	if indexes > baseIndexes+seed.indexPages {
		failures = append(failures, fmt.Sprintf("indexes of claims: %d blocks exceeds alone's %d plus claims_live's %d pages", indexes, baseIndexes, seed.indexPages))
	}
	readBlocks, aloneBlocks := pgplan.SharedBlocks(t, read.Plan), pgplan.SharedBlocks(t, alone.Plan)
	if readBlocks.Hit+readBlocks.Read > aloneBlocks.Hit+aloneBlocks.Read+seed.revisits+seed.indexPages {
		failures = append(failures, fmt.Sprintf("whole statement: %d blocks exceeds alone's %d plus %d revisits and %d live-index pages",
			readBlocks.Hit+readBlocks.Read, aloneBlocks.Hit+aloneBlocks.Read, seed.revisits, seed.indexPages))
	}
	slices.Sort(failures)
	return failures
}

func TestTheSpreadSeedBarsCountEachRelation(t *testing.T) {
	t.Parallel()
	execution := func(total, heap, indexes, deliveries, catalog int64) relationExecution {
		return relationExecution{
			Measurement: pgplan.Measurement{Plan: json.RawMessage(fmt.Sprintf(`{"Node Type":"Result","Shared Hit Blocks":%d}`, total))},
			relations: map[string]relationAccess{
				"public.claims":                  {table: "public.claims", owner: "public.claims", user: true, blocks: heap},
				"public.claims_live":             {table: "public.claims", owner: "public.claims", index: true, user: true, blocks: indexes},
				"public.pending_task_deliveries": {table: "public.pending_task_deliveries", owner: "public.pending_task_deliveries", user: true, blocks: deliveries},
				"pg_catalog.pg_am":               {table: "pg_catalog.pg_am", owner: "pg_catalog.pg_am", blocks: catalog},
			},
		}
	}
	alone := execution(17796, 17625, 24, 133, 0)
	seed := spreadSeed{revisits: 7, indexPages: 24}
	for _, tc := range []struct {
		name string
		read relationExecution
		want string
	}{
		{"three heap rereads allowed", execution(17799, 17628, 24, 133, 0), ""},
		{"all seven revisits allowed", execution(17803, 17632, 24, 133, 0), ""},
		{"heap above its allowance", execution(17804, 17633, 24, 133, 0), "heap of claims"},
		{"one extra walk of the live index allowed", execution(17820, 17625, 48, 133, 0), ""},
		{"indexes above their allowance", execution(17821, 17625, 49, 133, 0), "indexes of claims"},
		{"another user relation", execution(17797, 17625, 24, 134, 0), "public.pending_task_deliveries"},
		{"a catalog relation", execution(17797, 17625, 24, 133, 1), "pg_catalog.pg_am"},
		{"whole statement at its allowance", execution(17827, 17625, 24, 133, 0), ""},
		{"whole statement above its allowance", execution(17828, 17625, 24, 133, 0), "whole statement"},
		{"token-ordered control", execution(25356, 25199, 24, 133, 0), "heap of claims"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failures := strings.Join(spreadFailures(t, tc.read, alone, seed), "\n")
			if tc.want == "" && failures != "" || tc.want != "" && !strings.Contains(failures, tc.want) {
				t.Errorf("spread failures = %q, want %q", failures, tc.want)
			}
		})
	}
}

func TestTheMeasuredRelationControlsDetectUncountedWork(t *testing.T) {
	t.Parallel()
	plan := json.RawMessage(`{"Node Type":"Hash Join","Shared Hit Blocks":30,"Plans":[
		{"Node Type":"Bitmap Heap Scan","Relation Name":"claims","Shared Hit Blocks":20,"Plans":[
			{"Node Type":"Bitmap Index Scan","Index Name":"claims_live","Shared Hit Blocks":4}]},
		{"Node Type":"Hash","Shared Hit Blocks":10,"Plans":[
			{"Node Type":"Seq Scan","Relation Name":"pending_task_deliveries","Shared Hit Blocks":10}]}]}`)
	execution := relationExecution{Measurement: pgplan.Measurement{Plan: plan}, relations: map[string]relationAccess{
		"public.claims":                  {table: "public.claims", owner: "public.claims", user: true, blocks: 14},
		"public.claims_live":             {table: "public.claims", owner: "public.claims", index: true, user: true, blocks: 4},
		"pg_toast.pg_toast_1":            {table: "pg_toast.pg_toast_1", owner: "public.claims", user: true, blocks: 2},
		"public.pending_task_deliveries": {table: "public.pending_task_deliveries", owner: "public.pending_task_deliveries", user: true, blocks: 10},
	}}
	if failures, tables := measuredPlanFailures(t, execution); len(failures) != 0 || tables != 2 {
		t.Fatalf("per-table plan check = %v, %d tables; want none, two", failures, tables)
	}
	before := maps.Clone(execution.relations)
	bad := execution.relations["public.claims"]
	bad.blocks++
	execution.relations["public.claims"] = bad
	if failures, _ := measuredPlanFailures(t, execution); !strings.Contains(strings.Join(failures, "\n"), "public.claims counters report 21") {
		t.Errorf("an extra user-table access passes: %v", failures)
	}
	if moved := movingMeasuredRelations(measuredRelationDelta(before, before)); len(moved) != 0 {
		t.Errorf("unchanged samples report movement: %v", moved)
	}
	if moved := movingMeasuredRelations(measuredRelationDelta(before, execution.relations)); len(moved) != 1 || !strings.Contains(moved[0], "public.claims") {
		t.Errorf("the null-interval control missed a claim access: %v", moved)
	}
	parallel := json.RawMessage(`{"Node Type":"Gather","Workers Launched":2,"Shared Hit Blocks":20,"Plans":[
		{"Node Type":"Seq Scan","Relation Name":"claims","Shared Hit Blocks":20,
			"Workers":[{"Worker Number":0,"Shared Hit Blocks":8},{"Worker Number":1,"Shared Hit Blocks":6}]}]}`)
	if tables := measuredPlanTables(t, parallel); tables["claims"] != 20 {
		t.Errorf("worker-inclusive plan counts = %v, want claims=20 without counting worker detail twice", tables)
	}
}

func TestTheMeasuredRelationProtocolCountsOneExecution(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_CLAIMS_MEASURE") == "" {
		t.Skip("LEGION_CLAIMS_MEASURE is unset: the protocol needs permission to SET track_counts, as the gated measurement does")
	}
	ctx := context.Background()
	st := migratedStore(t)
	if _, err := st.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select 'legion-alpha-alpha-' || n || '-implementer', 'alpha', 'ALPHA-1', 'ALPHA-' || n, 'implementer', 1, '', '',
		'idle', 0, 0, 0, 0 from generate_series(1, 100) n;`+claimseed.WithoutAutovacuum); err != nil {
		t.Fatal(err)
	}
	config := st.pool.Config().ConnConfig.Copy()
	st.Close()
	meter := newMeasuredRelationMeter(t, config)
	statement := &pgplan.Statement{SQL: "select token from claims where project = any($1::text[]) and not retired order by token", Args: []any{[]string{"alpha"}}}
	for _, form := range []pgplan.Form{pgplan.Generic, pgplan.Custom} {
		execution := meter.measure(t, "small relation-count fixture", statement, form, true, false)
		if execution.RowsRead != 100 {
			t.Errorf("%s read %d claims, want one execution's 100", form, execution.RowsRead)
		}
		if execution.relations["public.claims"].blocks == 0 || execution.tables == 0 {
			t.Errorf("%s recorded no heap access or matched user tables", form)
		}
		indexed := meter.measure(t, "small index-fetch fixture", statement, form, true, true)
		if indexed.HeapRowsFetched != 100 {
			t.Errorf("%s fetched %d heap rows for 100 index-selected claims, want 100 without counting the index twice", form, indexed.HeapRowsFetched)
		}
	}
}

func measureSpreadSeed(t *testing.T) spreadSeed {
	t.Helper()
	ctx := context.Background()
	dsn, seeding, counts := seededClaimsAtBase(t, measuredSpreadSeed)
	seed := spreadSeed{counts: counts}
	migrateClaimsAtHead(t, seeding)
	if err := seeding.pool.QueryRow(ctx, `select pg_relation_size('claims') / current_setting('block_size')::bigint,
		count(distinct (ctid::text::point)[0]), count(distinct (ctid::text::point)[0]) filter (where not retired),
		pg_relation_size('claims_live') / current_setting('block_size')::bigint from claims`).
		Scan(&seed.tablePages, &seed.claimPages, &seed.livePages, &seed.indexPages); err != nil {
		t.Fatal(err)
	}
	if seed.claimPages != seed.livePages {
		t.Fatalf("the second seed has %d occupied pages, but only %d hold a live claim", seed.claimPages, seed.livePages)
	}
	if err := seeding.pool.QueryRow(ctx, `with live as (
		select (ctid::text::point)[0] as page, lag((ctid::text::point)[0]) over (order by project, tree, ctid) as previous
		from claims where not retired)
		select (select count(*) from (select distinct (ctid::text::point)[0], project, tree from claims where not retired) keys) - $1,
		count(*) filter (where page is distinct from previous), count(*) filter (where page is distinct from previous) - $1 from live`,
		seed.livePages).Scan(&seed.revisits, &seed.walkPages, &seed.walkRevisits); err != nil {
		t.Fatal(err)
	}
	config := seeding.pool.Config().ConnConfig.Copy()
	seeding.Close()
	meter := pgplan.New(t, "claims")
	st := meteredStore(t, dsn, meter)
	statements := map[string]*pgplan.Statement{}
	calls := liveReadCalls(ctx, st)
	for _, key := range liveReads {
		meter.Reset()
		if err := calls[key](); err != nil {
			t.Fatal(err)
		}
		sent := meter.Statements()
		if len(sent) != 1 {
			t.Fatalf("%s sent %d statements reading claims, want one", key, len(sent))
		}
		statements[key] = sent[0]
	}
	meter.Reset()
	if err := calls[recentClaimIssues](); err != nil {
		t.Fatal(err)
	}
	recent := meter.Statements()
	if len(recent) != 1 || len(recent[0].Measured) != 2 {
		t.Fatalf("%s on the second seed sent %d statements reading claims, want one measured in both forms", recentClaimIssues, len(recent))
	}
	requireThroughClaimsLive(t, recentClaimIssues, "the second seed", recent[0])
	st.Close()
	counter := newMeasuredRelationMeter(t, config)
	for _, key := range liveReads {
		for _, form := range []pgplan.Form{pgplan.Generic, pgplan.Custom} {
			row := liveReadRow{key: key}
			row.read = counter.measure(t, key, statements[key], form, true, false)
			row.alone = counter.measure(t, key, statements[key], form, false, false)
			for _, failure := range spreadFailures(t, row.read, row.alone, seed) {
				t.Errorf("%s, %s on the second seed: %s", key, form, failure)
			}
			seed.rows = append(seed.rows, row)
		}
	}
	if _, err := counter.execute.Exec(ctx, `drop index claims_live;
		create index claims_live_token_order on claims (project, md5(token)) with (deduplicate_items = off) where not retired`,
		pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	const idle = "internal/store Store.IdlePods 1"
	for _, form := range []pgplan.Form{pgplan.Generic, pgplan.Custom} {
		control := counter.measure(t, "IdlePods token-ordered control", statements[idle], form, true, true)
		if !slices.ContainsFunc(pgplan.IndexScans(t, control.Plan, "claims"), func(node pgplan.Node) bool {
			return node.Type == "Index Scan" && node.Index == "claims_live_token_order"
		}) {
			t.Fatalf("the control did not use its token-ordered plain index scan:\n%s", pgplan.Outline(t, control.Plan))
		}
		for _, row := range seed.rows {
			if row.key != idle || row.control || row.read.Form != form {
				continue
			}
			failures := spreadFailures(t, control, row.alone, seed)
			if !strings.Contains(strings.Join(failures, "\n"), "heap of claims") {
				t.Errorf("the token-ordered %s control passes the heap bar: %v", form, failures)
			}
			t.Logf("token-ordered %s control rejected: %s", form, strings.Join(failures, "; "))
			seed.rows = append(seed.rows, liveReadRow{key: idle, control: true, read: control, alone: row.alone})
			break
		}
	}
	return seed
}

<<<<<<< ours
func writeSpreadTable(t *testing.T, table *strings.Builder, seed spreadSeed) {
	t.Helper()
	fmt.Fprintf(table, "\nSecond seed: %d claims, %d live. Setting = random_page_cost %s; alone changes no planner setting. "+
		"Each side is one cached execution after a warm execution, forced statistics flush and commit; a fresh sampling snapshot has track_counts off. "+
		"Every null interval has zero changes and pg_stat_activity lists only those two connections. "+
		"Each user table's heap, TOAST and index deltas equal its plan nodes less their children, workers included. "+
		"Unlisted relations have zero block accesses.\n\n", seed.counts[0], seed.counts[1], storetext.LiveReadPageCost)
	table.WriteString("| Read | Plan | Side | Hits | Reads | Rows read | Heap rows fetched | Workers | ms | Heap physical / occupied / live pages | claims_live pages | Revisits | Walk page visits / excess | User tables matched | Nodes (inclusive hit+read) | Relation accesses (hit+read) |\n")
	table.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | --- | ---: | ---: | --- | ---: | --- | --- |\n")
	for _, row := range seed.rows {
		for _, side := range []struct {
			name      string
			execution relationExecution
		}{{"setting", row.read}, {"alone", row.alone}} {
			if row.control {
				side.name = "token-order control: " + side.name
			}
			blocks := pgplan.SharedBlocks(t, side.execution.Plan)
			var nodes, relations []string
			for _, node := range pgplan.Nodes(t, side.execution.Plan) {
				nodes = append(nodes, fmt.Sprintf("%s %d+%d", node.String(), int64(node.SharedHitBlocks), int64(node.SharedReadBlocks)))
			}
			for _, name := range slices.Sorted(maps.Keys(side.execution.relations)) {
				if access := side.execution.relations[name]; access.blocks != 0 {
					relations = append(relations, fmt.Sprintf("%s=%d", name, access.blocks))
				}
			}
			fmt.Fprintf(table, "| %s | %s | %s | %d | %d | %d | %d | %d | %.3f | %d / %d / %d | %d | %d | %d / %d | %d | %s | %s |\n",
				strings.TrimPrefix(row.key, "internal/"), side.execution.Form, side.name, blocks.Hit, blocks.Read,
				side.execution.RowsRead, side.execution.HeapRowsFetched, side.execution.Workers, side.execution.ExecutionTime,
				seed.tablePages, seed.claimPages, seed.livePages, seed.indexPages, seed.revisits, seed.walkPages, seed.walkRevisits,
				side.execution.tables, strings.Join(nodes, "; "), strings.Join(relations, "; "))
		}
	}
}

// Each problem pair and moved read is recorded beside the merge base, on its schema. Both
// statements of a pair must return the same number of rows, above zero, so a pair whose two
// answers differ in size, or are empty, fails. Only a statement whose texts this change writes
// (changedStatement) has a cost bar against that base: at this head, StepAgentClaims must read
// fewer shared blocks. EveryClaimOfProjectTx also has serial rows without a bar, because this
// change leaves its text alone.
||||||| base
// The problem statements and each statement whose texts this change writes, main's and the new
// one, measured on a test Postgres seeded with ten times production's claims: shared hits, shared
// reads, rows read and heap rows fetched (pgplan's counters) and time a call, each in the plan
// PostgreSQL chooses; and the time the claims_reads migration takes on that seed. No autovacuum
// worker vacuums or analyzes a table of the seed or of a copy of it, so no copy's visibility map
// or statistics move during the run (seededBeforeClaimsReads). main's statements
// run on main's storage and indexes, a copy of the seeded database before the migration, with the
// values the new statement was sent with (the leading ones a shorter text takes). A main statement
// whose historical text contains a placeholder or has several alternatives is
// sent through the current code in its historical form (mainCalls), and is
// compared with the retained historical text. Changed pairs must send a text
// different from their own retained historical alternatives. The test fails if
// the new statement reads more blocks than the historical one, if a problem
// statement does not read fewer, or if the migration takes 30 s or more. A statement whose
// answer is every claim of the seed is held instead to main's hits and reads plus the pages the
// migration adds to claims, measured on the seed: the stored column retired that the migration
// adds widens each row, and such a read's cost is the whole table. That pair is also measured in
// both plan forms with max_parallel_workers_per_gather = 0, local to each measurement's own
// transaction, and only these serial counts are bounded. main's 2-worker plan counted 17,993 and
// 18,000 blocks in two runs of the same code. Both the ordinary measurements, without a bound,
// and the serial measurements have their own rows in the table.
// A migration that leaves claims fewer pages than main's fails it too.
=======
// The problem statements and each statement whose texts this change writes, main's and the new
// one, measured on a test Postgres seeded with ten times production's claims: shared hits, shared
// reads, rows read and heap rows fetched (pgplan's counters) and time a call, each in the plan
// PostgreSQL chooses; and the time the claims_reads migration takes on that seed. No autovacuum
// worker vacuums or analyzes a table of the seed or of a copy of it, so no copy's visibility map
// or statistics move during the run (seededBeforeClaimsReads). main's statements
// run on main's storage and indexes, a copy of the seeded database before the migration, with the
// values the new statement was sent with (the leading ones a shorter text takes). A main statement
// whose historical text contains a placeholder or has several alternatives cannot be sent from
// claims-statements-at-main.txt, and fails the run. Each main statement is compared with the
// retained historical text. Changed pairs must send a text
// different from their own retained historical alternatives. The test fails if
// the new statement reads more blocks than the historical one, if a problem
// statement does not read fewer, or if the migration takes 30 s or more. A statement whose
// answer is every claim of the seed is held instead to main's hits and reads plus the pages the
// migration adds to claims, measured on the seed: the stored column retired that the migration
// adds widens each row, and such a read's cost is the whole table. That pair is also measured in
// both plan forms with max_parallel_workers_per_gather = 0, local to each measurement's own
// transaction, and only these serial counts are bounded. main's 2-worker plan counted 17,993 and
// 18,000 blocks in two runs of the same code. Both the ordinary measurements, without a bound,
// and the serial measurements have their own rows in the table.
// A migration that leaves claims fewer pages than main's fails it too.
>>>>>>> theirs
//
// The base has every migration except claims_without_deduplication. The head applies that
// migration under 30 s, then times BuildClaimIndexes separately, with no duration bound.
// Each of liveReads uses claims_live on the first seed, and each of shownReads its index, which
// RecentClaimIssues also uses on the second seed; recordedNames and RecentClaimIssues read no more
// than their pins (shownReadPins). The second seed, whose every occupied heap page holds a live
// claim, counts one execution per side and plan form, checks its four per-relation bounds and
// rejects the token-ordered control's extra heap work.
func TestClaimsStatementsAtTenTimesProduction(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_CLAIMS_MEASURE") == "" {
		t.Skip("LEGION_CLAIMS_MEASURE is unset: the run seeds 141,000 claims, too large for each CI run; set it to 1 to measure")
	}
	ctx := context.Background()
	before, beforeStore, counts := seededClaimsAtBase(t, measuredSeed)
	mainPages := claimsPages(t, beforeStore)
	beforeStore.Close()

	migrated := pgplan.Copy(t, before)
	migrating, err := Open(ctx, migrated)
	if err != nil {
		t.Fatal(err)
	}
	migration := measurementMigration(t)
	began := time.Now()
	if _, err := migrating.apply(ctx, migration); err != nil {
		t.Fatalf("apply %s on the seed: %v", migration.Name, err)
	}
	took := time.Since(began)
	if took >= 30*time.Second {
		t.Errorf("claims_without_deduplication took %s on the seed, want under 30 s", took)
	}
	began = time.Now()
	if err := migrating.BuildClaimIndexes(ctx); err != nil {
		t.Fatalf("build the online indexes on the first seed: %v", err)
	}
	buildTime := time.Since(began)
	migratedPages := claimsPages(t, migrating)
	migrating.Close()
	growth := migratedPages - mainPages
	t.Logf("claims_without_deduplication took %s and the online build of claims_architect %s on %d claims, %d live; heap pages %d → %d",
		took, buildTime, counts[0], counts[1], mainPages, migratedPages)
	if growth < 0 {
		t.Errorf("the migration leaves claims %d pages, fewer than main's %d on the seed", migratedPages, mainPages)
	}

	nowMeter := pgplan.New(t, "claims")
	nowStore := meteredStore(t, pgplan.Copy(t, migrated), nowMeter)
	mainMeter := pgplan.New(t, "claims")
	mainStore := meteredStore(t, pgplan.Copy(t, before), mainMeter)

	records := record.NewStore()
	tx := func(body func(ctx context.Context, tx pgx.Tx) error) func() error {
		return func() error { return Transact(ctx, nowStore.pool, body) }
	}
	var members []string
	for i := 1; i <= 5040; i++ {
		members = append(members, "ALPHA-"+strconv.Itoa(i))
	}
<<<<<<< ours
	// The standalone whole-project read sends EveryClaimOfProjectTx in its own transaction, as
	// the boot and whole-state callers do.
||||||| base
	roots := []string{"ALPHA-1", "ALPHA-201", "ALPHA-401", "ALPHA-601", "ALPHA-801"}
	token := claim.Token("legion-alpha-alpha-7-implementer")
	sweepAt := time.Now()
	// The statement of each Tx read that a standalone read runs in a read-only transaction of its
	// own (EveryClaimOfProject, ClaimOfProject, IssueClaims, IssuesClaims) is sent through that
	// standalone read: the call the boot, the supervisor and the Sandbox runtime make.
=======
	roots := []string{"ALPHA-1", "ALPHA-201", "ALPHA-401", "ALPHA-601", "ALPHA-801"}
	token := claim.Token("legion-alpha-alpha-7-implementer")
	// The statement of each Tx read that a standalone read runs in a read-only transaction of its
	// own (EveryClaimOfProject, ClaimOfProject, IssueClaims, IssuesClaims) is sent through that
	// standalone read: the call the boot, the supervisor and the Sandbox runtime make.
>>>>>>> theirs
	calls := map[string]func() error{
		"internal/record Postgres.SessionClaimsTree 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			// The session of the tree's last claim in its index's order, a retired child's:
			// production's read of this statement took 718 shared blocks a call, the cost of a read
			// that walks most of a tree before it finds its session.
			_, err := records.SessionClaimsTree(ctx, tx, "ALPHA-1", "ses-r115704")
			return err
		}),
		"internal/record Postgres.ArchitectIssueOfSession 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := records.ArchitectIssueOfSession(ctx, tx, "ALPHA-1", "ses-r115700")
			return err
		}),
		"internal/store Store.EveryClaimOfProjectTx 1": func() error { _, err := nowStore.EveryClaimOfProject(ctx, "alpha"); return err },
		"internal/record Postgres.ProjectClaims 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ProjectClaims(ctx, tx, "alpha", members)
			return err
		}),
		"internal/store readIdleView 2": tx(func(ctx context.Context, tx pgx.Tx) error {
<<<<<<< ours
			_, err := readIdleView(ctx, tx, "alpha", "ALPHA-7", nil)
||||||| base
		"internal/store readIdleView 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := readIdleView(ctx, tx, "alpha", "ALPHA-7", nil)
=======
			_, err := readIdleView(ctx, tx, "alpha", "ALPHA-7")
>>>>>>> theirs
			return err
		}),
		"internal/record Postgres.RoleHolders 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.RoleHolders(ctx, tx, "ALPHA-7")
			return err
		}),
		"internal/record Postgres.HolderClaims 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.HolderClaims(ctx, tx, "alpha", "ALPHA")
			return err
		}),
		"internal/record Postgres.StepAgentClaims 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.StepAgentClaims(ctx, tx, "ALPHA-7")
			return err
		}),
<<<<<<< ours
||||||| base
		"internal/record Postgres.ArchitectLaunches 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ArchitectLaunches(ctx, tx, "alpha", roots)
			return err
		}),
		"internal/record Postgres.ArchitectServed 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := records.ArchitectServed(ctx, tx, "alpha", "ALPHA-1")
			return err
		}),
		"internal/record Postgres.HolderClaimsOfIssue 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.HolderClaimsOfIssue(ctx, tx, "alpha", "ALPHA", "ALPHA-7")
			return err
		}),
		"internal/record Postgres.SessionOfTree 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.SessionOfTree(ctx, tx, "ALPHA-1", "ses-r115704")
			return err
		}),
		"internal/store PodRecords.ClaimBySession 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := pods.ClaimBySession(ctx, tx, "ses-l2")
			return err
		}),
		"internal/store PodRecords.ClaimInReleaseBySession 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, _, _, err := pods.ClaimInReleaseBySession(ctx, tx, "ses-l2")
			return err
		}),
		"internal/store Store.ClaimOfProjectTx 1": func() error { _, _, err := nowStore.ClaimOfProject(ctx, "alpha", token); return err },
		"internal/store Store.ClaimsPage 1":       func() error { _, _, err := nowStore.ClaimsPage(ctx, "alpha", "", ClaimsPageLimit); return err },
		"internal/store Store.GrantClaim 1": func() error {
			_, _, err := nowStore.GrantClaim(ctx, "alpha", "ALPHA-7", "ALPHA-1", "ses-l32")
			return err
		},
		"internal/store Store.IdlePods 1":      func() error { _, err := nowStore.IdlePods(ctx, "alpha"); return err },
		"internal/store Store.IssueClaimsTx 1": func() error { _, err := nowStore.IssueClaims(ctx, "alpha", "ALPHA-7"); return err },
		"internal/store Store.IssuesClaimsTx 1": func() error {
			_, err := nowStore.IssuesClaims(ctx, "alpha", []string{"ALPHA-7", "ALPHA-8"})
			return err
		},
		"internal/store Store.MergedHeads 1": func() error {
			_, err := nowStore.MergedHeads(ctx, "alpha", "ALPHA-7")
			return err
		},
		"internal/store Store.ReleasedOwnersWithNoBackstop 1": func() error { _, err := nowStore.ReleasedOwnersWithNoBackstop(ctx, "alpha"); return err },
		"internal/store Store.TreeLiveClaims 1":               func() error { _, err := nowStore.TreeLiveClaims(ctx, "alpha", "ALPHA-1"); return err },
		"internal/store liveClaimsOf 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := liveClaimsOf(ctx, tx, "alpha")
			return err
		}),
		"internal/store pendingTreeClaims 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := pendingTreeClaims(ctx, tx, "alpha", "ALPHA-1")
			return err
		}),
		"internal/store upsertClaim 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			stored, err := ClaimTx(ctx, tx, token)
			if err != nil {
				return err
			}
			nowMeter.Reset()
			stored.State = supervise.StateWorking
			return upsertClaim(ctx, tx, stored)
		}),
		// The read of one issue's holds a decision of that issue's pod makes, on an issue whose
		// hold stands (measuredSeedHolds).
		"internal/store Store.PausePodHoldsSince 1": func() error {
			_, err := nowStore.PausePodHoldsSince(ctx, "ALPHA", sweepAt.Add(-time.Hour), sweepAt, []string{"ALPHA-7"})
			return err
		},
=======
		"internal/record Postgres.ArchitectLaunches 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ArchitectLaunches(ctx, tx, "alpha", roots)
			return err
		}),
		"internal/record Postgres.ArchitectServed 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := records.ArchitectServed(ctx, tx, "alpha", "ALPHA-1")
			return err
		}),
		"internal/record Postgres.HolderClaimsOfIssue 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.HolderClaimsOfIssue(ctx, tx, "alpha", "ALPHA", "ALPHA-7")
			return err
		}),
		"internal/record Postgres.SessionOfTree 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.SessionOfTree(ctx, tx, "ALPHA-1", "ses-r115704")
			return err
		}),
		"internal/store PodRecords.ClaimBySession 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := pods.ClaimBySession(ctx, tx, "ses-l2")
			return err
		}),
		"internal/store Store.ClaimOfProjectTx 1": func() error { _, _, err := nowStore.ClaimOfProject(ctx, "alpha", token); return err },
		"internal/store Store.ClaimsPage 1":       func() error { _, _, err := nowStore.ClaimsPage(ctx, "alpha", "", ClaimsPageLimit); return err },
		"internal/store Store.GrantClaim 1": func() error {
			_, _, err := nowStore.GrantClaim(ctx, "alpha", "ALPHA-7", "ALPHA-1", "ses-l32")
			return err
		},
		"internal/store Store.IssueClaimsTx 1": func() error { _, err := nowStore.IssueClaims(ctx, "alpha", "ALPHA-7"); return err },
		"internal/store Store.IssuesClaimsTx 1": func() error {
			_, err := nowStore.IssuesClaims(ctx, "alpha", []string{"ALPHA-7", "ALPHA-8"})
			return err
		},
		"internal/store Store.MergedHeads 1": func() error {
			_, err := nowStore.MergedHeads(ctx, "alpha", "ALPHA-7")
			return err
		},
		"internal/store Store.TreeLiveClaims 1": func() error { _, err := nowStore.TreeLiveClaims(ctx, "alpha", "ALPHA-1"); return err },
		"internal/store liveClaimsOf 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := liveClaimsOf(ctx, tx, "alpha")
			return err
		}),
		"internal/store pendingTreeClaims 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := pendingTreeClaims(ctx, tx, "alpha", "ALPHA-1")
			return err
		}),
		"internal/store upsertClaim 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			stored, err := ClaimTx(ctx, tx, token)
			if err != nil {
				return err
			}
			nowMeter.Reset()
			stored.State = supervise.StateWorking
			return upsertClaim(ctx, tx, stored)
		}),
>>>>>>> theirs
	}
	maps.Copy(calls, liveReadCalls(ctx, nowStore))
<<<<<<< ours
||||||| base
	// mainArgs is the values main's statement takes where they are not the new statement's.
	mainArgs := map[string][]any{
		"internal/record Postgres.ProjectClaims 1": {"alpha"},
	}
	// mainCalls sends the historical form through current code where the
	// fixture contains an unknown fragment.
	mainCalls := map[string]func() error{
		"internal/store Store.PausePodHoldsSince 1": func() error {
			_, err := mainStore.PausePodHoldsSince(ctx, "ALPHA", sweepAt.Add(-time.Hour), sweepAt, nil)
			return err
		},
	}
=======
	// mainArgs is the values main's statement takes where they are not the new statement's.
	mainArgs := map[string][]any{
		"internal/record Postgres.ProjectClaims 1": {"alpha"},
	}
>>>>>>> theirs
	atMain := readStatementTexts(t, "testdata/claims-statements-at-main.txt")
	var rows []measuredRow
	const everyClaimOfProject = "internal/store Store.EveryClaimOfProjectTx 1"
	// measuredNow is the statement each pair's call sent, as the run measured it, by the pair: the
	// statement of claims at the order its key names (statementOrder), since a function can send
	// another statement of claims before the one a pair measures.
	measuredNow := map[string]*pgplan.Statement{}
	pairs := readMeasuredPairs(t)
	for _, pair := range pairs {
		call, ok := calls[pair.now]
		if !ok {
			t.Errorf("the run measures no call of %s, a pair of claims-measured.txt", pair.now)
			continue
		}
		nowMeter.Reset()
		if err := call(); err != nil {
			t.Errorf("%s: %v", pair.now, err)
			continue
		}
		order, err := statementOrder(pair.now)
		if err != nil {
			t.Errorf("%s: %v", pair.now, err)
			continue
		}
		sent := nowMeter.Statements()
		if len(sent) < order {
			t.Errorf("%s: the call sent %d statements that read claims, fewer than the %d its key names", pair.now, len(sent), order)
			continue
		}
		statement := sent[order-1]
		if len(statement.Measured) != 2 {
			t.Errorf("%s: the call's statement %d that reads claims was not measured in both forms", pair.now, order)
			continue
		}
		measuredNow[pair.now] = statement
		if changedStatement(pair) && slices.ContainsFunc(atMain[pair.now], func(text string) bool {
			return historicalTextMatches(text, statement.SQL)
		}) {
			t.Errorf("%s: the call sent no text of it that main's texts of it lack, so the run would measure a form main sent:\n%s", pair.now, statement.SQL)
			continue
		}
		mainTexts := atMain[pair.main]
<<<<<<< ours
		if len(mainTexts) != 1 || unreadHistoricalSQL.MatchString(mainTexts[0]) {
			t.Errorf("main's %s needs one readable text, got %q", pair.main, mainTexts)
||||||| base
		mainCall, throughCode := mainCalls[pair.now]
		mainMeter.Reset()
		switch {
		case throughCode:
			if err := mainCall(); err != nil {
				t.Errorf("main's %s through the current code: %v", pair.main, err)
				continue
			}
		case len(mainTexts) != 1:
			t.Errorf("main's %s, the pair of %s, has %d texts, so it cannot be sent from claims-statements-at-main.txt, and mainCalls holds no call that sends it",
				pair.main, pair.now, len(mainTexts))
=======
		mainMeter.Reset()
		switch {
		case len(mainTexts) != 1:
			t.Errorf("main's %s, the pair of %s, has %d texts, so it cannot be sent from claims-statements-at-main.txt",
				pair.main, pair.now, len(mainTexts))
>>>>>>> theirs
			continue
<<<<<<< ours
		}
		if parameters(mainTexts[0]) != len(statement.Args) {
			t.Errorf("main's %s takes %d parameters, the head sent %d", pair.main, parameters(mainTexts[0]), len(statement.Args))
			continue
		}
		mainMeter.Reset()
		if _, err := ReadOnly(ctx, mainStore.pool, "measure the base's statement", func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
			_, err := tx.Exec(ctx, mainTexts[0], statement.Args...)
			return struct{}{}, err
		}); err != nil {
			t.Errorf("main's %s: %v", pair.main, err)
||||||| base
		case unreadHistoricalSQL.MatchString(mainTexts[0]):
			t.Errorf("main's %s, the pair of %s, holds %s, a part the historical extraction could not read, so it cannot be sent from claims-statements-at-main.txt, and mainCalls holds no call that sends it",
				pair.main, pair.now, unreadHistoricalSQL.FindString(mainTexts[0]))
=======
		case unreadHistoricalSQL.MatchString(mainTexts[0]):
			t.Errorf("main's %s, the pair of %s, holds %s, a part the historical extraction could not read, so it cannot be sent from claims-statements-at-main.txt",
				pair.main, pair.now, unreadHistoricalSQL.FindString(mainTexts[0]))
>>>>>>> theirs
			continue
		}
		mainSent := mainMeter.Statements()
		if len(mainSent) != 1 || len(mainSent[0].Measured) != 2 {
			t.Errorf("main's %s was not measured", pair.main)
			continue
		}
		for form := range 2 {
			rows = append(rows, measuredRow{pair: pair, main: mainSent[0].Measured[form], now: statement.Measured[form]})
		}
		if pair.now == everyClaimOfProject {
			settings := map[string]string{"max_parallel_workers_per_gather": "0"}
			for _, form := range []pgplan.Form{pgplan.Generic, pgplan.Custom} {
				mainSerial, err := measureWithStore(ctx, mainMeter, mainStore.pool, mainSent[0], form, settings)
				if err != nil {
					t.Errorf("main's %s, %s plan with no workers: %v", pair.main, form, err)
					continue
				}
				nowSerial, err := measureWithStore(ctx, nowMeter, nowStore.pool, statement, form, settings)
				if err != nil {
					t.Errorf("%s, %s plan with no workers: %v", pair.now, form, err)
					continue
				}
				if mainSerial.Workers != 0 || nowSerial.Workers != 0 {
					t.Errorf("%s, %s plan with no workers: main's %s launched %d workers and the new statement launched %d, want zero for both",
						pair.now, form, pair.main, mainSerial.Workers, nowSerial.Workers)
				}
				rows = append(rows, measuredRow{pair: pair, main: mainSerial, now: nowSerial, noWorkers: true})
			}
		}
	}
	// firstSeed is the statement key sent on the first seed: its pair's, else that of a call of it
	// alone.
	firstSeed := func(key string) *pgplan.Statement {
		if statement := measuredNow[key]; statement != nil {
			return statement
		}
		nowMeter.Reset()
		if err := calls[key](); err != nil {
			t.Fatalf("%s on the first seed: %v", key, err)
		}
		sent := nowMeter.Statements()
		if len(sent) != 1 || len(sent[0].Measured) != 2 {
			t.Fatalf("%s on the first seed was not measured in both forms", key)
		}
		return sent[0]
	}
	// The first bound: on the first seed each live read reads claims through claims_live.
	for _, key := range liveReads {
		requireThroughClaimsLive(t, key, "the first seed", firstSeed(key))
	}
	type shownRow struct {
		key      string
		measured pgplan.Measurement
	}
	var shown []shownRow
	for _, key := range shownReads {
		statement := firstSeed(key)
		requireThroughClaimsLive(t, key, "the first seed", statement)
		for _, measured := range statement.Measured {
			shown = append(shown, shownRow{key: key, measured: measured})
			blocks := pgplan.SharedBlocks(t, measured.Plan)
			if pin, pinned := shownReadPins[key]; pinned && blocks.Hit+blocks.Read > pin {
				t.Errorf("%s, %s plan on the first seed: %d shared blocks a call, above its pin of %d", key, measured.Form, blocks.Hit+blocks.Read, pin)
			}
		}
	}
	nowStore.Close()
	mainStore.Close()

	var table strings.Builder
	commit := os.Getenv("LEGION_CLAIMS_MEASURE_COMMIT")
	fmt.Fprintf(&table, "Measured at commit %s, %s. Main is merge base b6a63ec1f8ec3d28a550ee95df190fa52daa007b. "+
		"The seed holds %d claims, %d live; claims_without_deduplication took %s (under 30 s required), "+
		"and the online build of claims_architect %s (recorded, no duration bound). Heap pages main → head: %d → %d, growth %d.\n\n",
		commit, time.Now().UTC().Format(time.RFC3339), counts[0], counts[1], took, buildTime, mainPages, migratedPages, growth)
	table.WriteString(measuredProduction)
	table.WriteString("\nOnly statements whose texts this change writes have a bar against main: StepAgentClaims below main; all other pairs, the moved IdlePods and the serial whole-project rows are recorded without that bar.\n\n")
	table.WriteString("| Pair | Statement now (main's) | Plan | Hits main → new | Reads main → new | Rows read main → new | Heap rows main → new | Workers main → new | ms main → new |\n")
	table.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, row := range rows {
		mainBlocks, nowBlocks := pgplan.SharedBlocks(t, row.main.Plan), pgplan.SharedBlocks(t, row.now.Plan)
		main := row.pair.main
		if main == row.pair.now {
			main = "same"
		}
		plan := row.now.Form.String()
		if row.noWorkers {
			plan += ", no workers"
		}
		fmt.Fprintf(&table, "| %s | %s (%s) | %s | %d → %d | %d → %d | %d → %d | %d → %d | %d → %d | %.3f → %.3f |\n",
			row.pair.kind, strings.TrimPrefix(row.pair.now, "internal/"), strings.TrimPrefix(main, "internal/"), plan,
			mainBlocks.Hit, nowBlocks.Hit, mainBlocks.Read, nowBlocks.Read, row.main.RowsRead, row.now.RowsRead,
			row.main.HeapRowsFetched, row.now.HeapRowsFetched, row.main.Workers, row.now.Workers,
			row.main.ExecutionTime, row.now.ExecutionTime)
		if mainReturned, nowReturned := returnedRows(t, row.main.Plan), returnedRows(t, row.now.Plan); mainReturned != nowReturned || nowReturned == 0 {
			t.Errorf("%s against main's %s, %s plan: the statement now returned %d rows and main's %d, want the same number on both sides, above 0",
				row.pair.now, row.pair.main, plan, nowReturned, mainReturned)
		}
		if !changedStatement(row.pair) || row.pair.now == everyClaimOfProject && !row.noWorkers {
			continue
		}
		mainTotal, nowTotal := mainBlocks.Hit+mainBlocks.Read, nowBlocks.Hit+nowBlocks.Read
		bound, named := mainTotal, fmt.Sprintf("main's %d", mainTotal)
		if row.pair.now == everyClaimOfProject {
			bound = mainTotal + growth
			named = fmt.Sprintf("%d, serial main's %d plus the %d pages the migration adds to claims", bound, mainTotal, growth)
		}
		if nowTotal > bound {
			t.Errorf("%s, %s plan: %d shared blocks a call, above %s", row.pair.now, plan, nowTotal, named)
		}
		if row.pair.kind == "problem" && row.pair.now != everyClaimOfProject && nowTotal >= mainTotal {
			t.Errorf("%s, %s plan: %d shared blocks a call, not below main's %d", row.pair.now, row.now.Form, nowTotal, mainTotal)
		}
	}
	table.WriteString("\nThe reads of the shown claims on the first seed, each held to its index and, where it has one, its pin:\n\n")
	table.WriteString("| Read | Plan | Hits | Reads | Hits + reads | Pin | Rows read | Heap rows | Workers | ms |\n")
	table.WriteString("| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, row := range shown {
		blocks := pgplan.SharedBlocks(t, row.measured.Plan)
		pin := "none"
		if bound, pinned := shownReadPins[row.key]; pinned {
			pin = strconv.FormatInt(bound, 10)
		}
		fmt.Fprintf(&table, "| %s | %s | %d | %d | %d | %s | %d | %d | %d | %.3f |\n",
			strings.TrimPrefix(row.key, "internal/"), row.measured.Form, blocks.Hit, blocks.Read, blocks.Hit+blocks.Read, pin,
			row.measured.RowsRead, row.measured.HeapRowsFetched, row.measured.Workers, row.measured.ExecutionTime)
	}
	// The table is written however the second seed's run ends, a seed or a migration that fails it
	// included, so the first seed's measurement is never lost to it.
	defer func() {
		t.Logf("cd-measured:\n%s", table.String())
		if out := os.Getenv("LEGION_CLAIMS_MEASURE_OUT"); out != "" {
			if err := os.WriteFile(out, []byte(table.String()), 0o644); err != nil {
				t.Errorf("write the table to %s: %v", out, err)
			}
		}
	}()

	writeSpreadTable(t, &table, measureSpreadSeed(t))
}

func measureWithStore(ctx context.Context, meter *pgplan.Meter, pool *Pool, statement *pgplan.Statement, form pgplan.Form, settings map[string]string) (pgplan.Measurement, error) {
	conn, unmark, err := pool.acquire(ctx)
	if err != nil {
		return pgplan.Measurement{}, err
	}
	defer func() { conn.Release(); unmark() }()
	return meter.MeasureWithConn(ctx, conn, statement, form, settings)
}

const measuredProduction = `Production reference (pg_stat_statements, read 2026-12-04T06:51Z; cumulative totals, not one window):

| Current answer | Identifiers | Calls | Rows/call | Shared blocks/call | ms/call | Total statement time | Share of the fifteen |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| SessionClaimsTree and ArchitectIssueOfSession | 1107445273577531898 | 28,516,106 | 1.0 | 718.4 | 2.55 | 72,804 s | 25.9% |
| EveryClaimOfProjectTx (the old whole-table read) | -6680175974217491167 and five older forms | 336,368 | 10,183.5 (newest form 14,051.5) | 6,186.6 | 319.6 | 107,504 s | 38.2% |
| ProjectClaims | -4304069063966398636 | 1,276,289 | 10,865.8 | 2,523.1 | 19.04 | 24,306 s | 8.6% |
| readIdleView | 2006726308036502224, 8360108939776936437, 7392393869661768958, 6678610108224746173 | 7,072,641 | 3.8 | 2,413.2 | 6.55 | 46,310 s | 16.5% |
| RoleHolders | 4177907504417738789 | 2,220,330 | 0.5 | 1,241.3 | 5.79 | 12,859 s | 4.6% |
| HolderClaims | -7370851940219361051 | 1,349,989 | 130.7 | 528.4 | 8.08 | 10,910 s | 3.9% |
| StepAgentClaims | -6829529945453213513 | 516,221 | 27.2 | 3,083.2 | 12.40 | 6,400 s | 2.3% |

Query Insights' whole-table reference, hash 4833663105834479403, 2026-12-03T17:00Z–2026-12-04T05:00Z: 0.22 calls/s, 2,031.6 ms/call, 6,399 shared blocks/call, 4.6% of instance statement time.
Query Insights, 2026-12-12T06:32Z–12:32Z: StepAgentClaims (14472854203231443478), 10,423 s; IdlePods (9999958406425664616), 8,206 s. IdlePods scanned the whole 3.4 GB heap under stale statistics.
StepAgentClaims: 41.6 ms/call in the 2026-12-11 counters; Query Insights mean 495 ms/call, 2026-12-12T04:44Z–10:44Z. These readers do not measure alike.

`
