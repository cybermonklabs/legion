package store

//ci:reads packages/daemon/**/*.go TestTheMeasuredPairsCoverTheProblemAndEveryChangedStatement walks every non-test .go file under packages/daemon (../..)

import (
	"bufio"
	"context"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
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
	var pairs []measuredPair
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 3 || (fields[0] != "problem" && fields[0] != "changed") {
			t.Fatalf("claims-measured.txt's line %q is not `problem|changed<TAB>now<TAB>main[<TAB>identifiers]`", line)
		}
		pair := measuredPair{kind: fields[0], now: fields[1], main: fields[2]}
		if len(fields) > 3 {
			pair.identifiers = fields[3]
		}
		pairs = append(pairs, pair)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return pairs
}

// readStatementTexts reads a dump of the inventory's walk (claims-statements-at-main.txt): each
// statement's line and its text.
func readStatementTexts(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimRight(string(raw), "\n"), "\n") {
		key, text, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatalf("the line %q of %s holds no tab", line, path)
		}
		texts[key] = text
	}
	return texts
}

// readInventoryMarks is each line of claims-statements.txt and whether it is marked changed.
func readInventoryMarks(t *testing.T) map[string]bool {
	t.Helper()
	marks := map[string]bool{}
	for _, line := range readInventory(t) {
		marks[line.key] = line.changed
	}
	return marks
}

// problemIdentifiers is the identifiers of the rows of the spec's Problem table: each must name a
// problem pair of claims-measured.txt.
var problemIdentifiers = []string{
	"1107445273577531898", "-6680175974217491167", "4833663105834479403", "-4304069063966398636",
	"2006726308036502224", "8360108939776936437", "7392393869661768958", "6678610108224746173",
	"4177907504417738789", "-7370851940219361051", "-6829529945453213513",
}

// measuredFailures is each way the pairs fail to cover the Problem table and every statement whose
// text this change wrote: now and atMain are each statement's text now and at main, marks the
// inventory's changed marks.
func measuredFailures(pairs []measuredPair, now, atMain map[string]string, marks map[string]bool) []string {
	var failures []string
	paired := map[string]bool{}
	identified := map[string]bool{}
	for _, pair := range pairs {
		paired[pair.now] = true
		if _, ok := now[pair.now]; !ok {
			failures = append(failures, fmt.Sprintf("the pair of %s names a statement the walk does not find", pair.now))
		}
		if _, ok := atMain[pair.main]; !ok {
			failures = append(failures, fmt.Sprintf("the pair of %s names main's %s, which main did not send", pair.now, pair.main))
		}
		switch pair.kind {
		case "problem":
			for _, id := range problemIdentifiers {
				if strings.Contains(pair.identifiers, id) {
					identified[id] = true
				}
			}
		case "changed":
			if !marks[pair.now] {
				failures = append(failures, fmt.Sprintf("the pair of %s is marked changed, and the inventory does not mark the statement changed", pair.now))
			}
		}
	}
	for _, id := range problemIdentifiers {
		if !identified[id] {
			failures = append(failures, fmt.Sprintf("no problem pair names the Problem table's %s", id))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(now)) {
		mainText, atMainToo := atMain[key]
		changed := !atMainToo || mainText != now[key]
		switch {
		case changed && !marks[key]:
			failures = append(failures, fmt.Sprintf("%s's text differs from main's, or is new, and the inventory does not mark it changed", key))
		case !changed && marks[key]:
			failures = append(failures, fmt.Sprintf("%s is marked changed, and its text is main's", key))
		case changed && !paired[key]:
			failures = append(failures, fmt.Sprintf("%s's text is this change's, and claims-measured.txt holds no pair of it", key))
		}
	}
	return failures
}

// claims-measured.txt holds a pair for each row of the spec's Problem table, by its identifiers,
// and for each statement whose text this change writes, and no other; which statements changed is
// read from each statement's text now (the inventory's walk) beside its text at main
// (claims-statements-at-main.txt), not from the inventory's marks alone, and the marks agree with
// it. A statement whose text changed while its mark did not, and a marked statement with no pair,
// each fail it (R3 of dispatch://INFRA-7786, cd-measured).
//
// testdata/claims-statements-at-main.txt holds the statement texts of main at the merge base of
// the change that measures, made with `go test ./internal/textcheck/ -run
// '^TestEveryStatementThatReadsClaimsIsInTheInventory$' -args -root=<main's packages/daemon>
// -dump-statements=<file>`. So the test is evidence for that change's measurement, not a lasting
// rule: main moves on, and a later change that measures writes the file again. It runs beside the
// measurement and skips without LEGION_CLAIMS_MEASURE, as TestClaimsStatementsAtTenTimesProduction
// does.
func TestTheMeasuredPairsCoverTheProblemAndEveryChangedStatement(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_CLAIMS_MEASURE") == "" {
		t.Skip("LEGION_CLAIMS_MEASURE is unset: the pairs hold this change's statements to main's texts at its merge base, evidence for its measurement and not a lasting rule; set it to 1 to check them beside the measurement")
	}
	result, err := claimwalk.Walk("../..", "claims")
	if err != nil {
		t.Fatal(err)
	}
	now := map[string]string{}
	for _, statement := range result.Statements {
		now[statement.Key()] = statement.Text
	}
	atMain := readStatementTexts(t, "testdata/claims-statements-at-main.txt")
	pairs, marks := readMeasuredPairs(t), readInventoryMarks(t)
	for _, failure := range measuredFailures(pairs, now, atMain, marks) {
		t.Error(failure)
	}

	planted := maps.Clone(now)
	planted["internal/store ReleasedClaimsOf 1"] += " and true"
	if failures := strings.Join(measuredFailures(pairs, planted, atMain, marks), "\n"); !strings.Contains(failures, "ReleasedClaimsOf 1's text differs") {
		t.Errorf("a planted change of a statement whose mark stays passes:\n%s", failures)
	}
	unpaired := slices.DeleteFunc(slices.Clone(pairs), func(pair measuredPair) bool { return pair.now == "internal/store Store.IdlePods 1" })
	if failures := strings.Join(measuredFailures(unpaired, now, atMain, marks), "\n"); !strings.Contains(failures, "Store.IdlePods 1's text is this change's") {
		t.Errorf("a marked statement with no pair passes:\n%s", failures)
	}
}

// measuredSeed writes ten times production's claims of project infra (spec R3 of
// dispatch://INFRA-7786): 141,000 claims, 25,200 of them live (5,040 issues of five roles each,
// INFRA-1 to INFRA-5040) and 115,800 retired (23,160 closed issues, INFRA-10001 to INFRA-33160),
// under 26 trees (roots INFRA-1, INFRA-201, …, INFRA-5001), each holding about 200 live issues and
// 890 closed ones, as a production tree holds the retired claims of its closed children; a pending
// delivery for about every fifth live claim, the issues rows of the live issues, 50 slots, and each
// claim's failure padded with 256 characters of digests, so the rows take about the room the
// Problem's read of 14,052 rows in 6,399 shared blocks took (a reference for the workload, not a
// measure of a row's width).
const measuredSeed = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation)
select format('legion-infra-infra-%s-%s', i, r.role), 'infra', 'INFRA-' || ((i - 1) / 200 * 200 + 1), 'INFRA-' || i, r.role, 1,
	'ses-l' || n, '', (array['working', 'idle', 'suspended', 'launching', 'ready'])[n % 5 + 1],
	md5(n::text) || md5(n::text || 'a') || md5(n::text || 'b') || md5(n::text || 'c') || md5(n::text || 'd') ||
	md5(n::text || 'e') || md5(n::text || 'f') || md5(n::text || 'g'), 0, 0, 0, 0, 1
from generate_series(0, 25199) as n,
	lateral (select n / 5 + 1 as i, (array['architect', 'planner', 'implementer', 'tester', 'reviewer'])[n % 5 + 1] as role) as r;
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation)
select format('legion-infra-infra-%s-%s', i, r.role), 'infra', 'INFRA-' || ((i - 10001) % 26 * 200 + 1), 'INFRA-' || i, r.role, 1,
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
// which a read through claims_live saves least (cd-measured of dispatch://INFRA-7786).
const measuredSpreadSeed = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation)
select token, project, tree, issue, role, generation, session, session_file, state,
	failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation
from (
	select format('legion-infra-infra-%s-%s', i, r.role), 'infra', 'INFRA-' || ((i - 1) / 200 * 200 + 1), 'INFRA-' || i, r.role, 1,
		'ses-l' || n, '', (array['working', 'idle', 'suspended', 'launching', 'ready'])[n % 5 + 1],
		md5(n::text) || md5(n::text || 'a') || md5(n::text || 'b') || md5(n::text || 'c') || md5(n::text || 'd') ||
		md5(n::text || 'e') || md5(n::text || 'f') || md5(n::text || 'g'), 0, 0, 0, 0, 1, (n + 0.5) / 25200
	from generate_series(0, 25199) as n,
		lateral (select n / 5 + 1 as i, (array['architect', 'planner', 'implementer', 'tester', 'reviewer'])[n % 5 + 1] as role) as r
	union all
	select format('legion-infra-infra-%s-%s', i, r.role), 'infra', 'INFRA-' || ((i - 10001) % 26 * 200 + 1), 'INFRA-' || i, r.role, 1,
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
select 'INFRA-' || i, 'INFRA-' || ((i - 1) / 200 * 200 + 1), 'INFRA', 'issue ' || i, 'implementing', 1, 'in_progress', lpad(i::text, 8, '0'), 0
from generate_series(1, 5040) as i;
insert into slots (issue, index, admitted_at) select 'INFRA-' || i, i, now() from generate_series(1, 50) as i;
analyze`

// measuredRow is one pair as the run measured it.
type measuredRow struct {
	pair      measuredPair
	main, now pgplan.Measurement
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

// seededBeforeClaimsReads is a database of the release before this change holding seed, a store on
// it, and how many claims it holds and how many of those are live. The pages of claims keep the
// free room a production table's updates leave, so a claim's write stays HOT as a turn's does there
// (R4), before the migration and after it alike.
func seededBeforeClaimsReads(t *testing.T, seed string) (string, *Store, [2]int) {
	t.Helper()
	ctx := context.Background()
	dsn, st := beforeClaimsReads(t)
	if _, err := st.pool.Exec(ctx, seed); err != nil {
		t.Fatalf("seed ten times production's claims: %v", err)
	}
	for _, statement := range []string{"alter table claims set (fillfactor = 70)", "vacuum full claims", "analyze claims"} {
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

// liveReads are the reads of the project's live claims, each by its inventory line: the reads that
// plan with liveReadPageCost (claims.go).
var liveReads = []string{"internal/store Store.LiveClaims 1", "internal/store Store.LiveClaimsTx 1", "internal/store Store.RecordClaimsTx 1"}

// liveReadCalls is a call of each of liveReads through st, by its inventory line, on the seeds'
// project, infra.
func liveReadCalls(ctx context.Context, st *Store) map[string]func() error {
	tx := func(body func(ctx context.Context, tx pgx.Tx) error) func() error {
		return func() error { return Transact(ctx, st.pool, body) }
	}
	return map[string]func() error{
		"internal/store Store.LiveClaims 1": func() error { _, err := st.LiveClaims(ctx, "infra"); return err },
		"internal/store Store.LiveClaimsTx 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := st.LiveClaimsTx(ctx, tx, "infra")
			return err
		}),
		"internal/store Store.RecordClaimsTx 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := st.RecordClaimsTx(ctx, tx, "infra", []string{"INFRA-7", "INFRA-1"})
			return err
		}),
	}
}

// requireThroughClaimsLive fails t unless each plan form of statement, the live read key sent on
// the first seed, reads claims through claims_live (an index scan of claims using it) and scans
// no claim sequentially, naming the read and the form.
func requireThroughClaimsLive(t *testing.T, key string, statement *pgplan.Statement) {
	t.Helper()
	for _, measured := range statement.Measured {
		throughLive := slices.ContainsFunc(pgplan.IndexScans(t, measured.Plan, "claims"), func(scan pgplan.Node) bool { return scan.Index == "claims_live" })
		if sequential := pgplan.SeqScans(t, measured.Plan, "claims"); !throughLive || len(sequential) > 0 {
			t.Errorf("%s, %s plan on the first seed: reads claims through claims_live %t and scans claims sequentially %d times, want claims_live and no sequential scan:\n%s",
				key, measured.Form, throughLive, len(sequential), pgplan.Outline(t, measured.Plan))
		}
	}
}

// spreadSeed is what the second seed measured: its claims and live claims, its pages, and each
// live read in each plan form.
type spreadSeed struct {
	counts [2]int
	// tablePages is the heap pages of claims, claimPages those of them that hold a claim (the
	// migration's rewrite of claims leaves a few empty pages at its end), livePages those that hold
	// a live claim, and indexPages the pages of claims_live.
	tablePages, claimPages, livePages, indexPages int64
	rows                                          []liveReadRow
}

// liveReadRow is one live read on the second seed in one plan form: as its store function sent it,
// with liveReadPageCost, and the same statement with the same values as PostgreSQL plans it alone.
type liveReadRow struct {
	key         string
	read, alone pgplan.Measurement
}

// measureSpreadSeed writes measuredSpreadSeed on a database of the release before this change,
// migrates it as the first seed's copy is migrated, and measures each live read on it twice: sent
// through its store function, and the same statement with the same values sent in a plain
// transaction with no planner setting changed, through the same meter. It fails where the
// function's read takes more shared blocks (hits and reads) a call than the plain one, in either
// plan form, naming the read, the form and both counts.
func measureSpreadSeed(t *testing.T) spreadSeed {
	t.Helper()
	ctx := context.Background()
	dsn, seeding, counts := seededBeforeClaimsReads(t, measuredSpreadSeed)
	seed := spreadSeed{counts: counts}
	migrateThrough(t, seeding, claimsReadsVersion)
	if _, err := seeding.pool.Exec(ctx, "analyze claims"); err != nil {
		t.Fatal(err)
	}
	if err := seeding.pool.QueryRow(ctx, `select pg_relation_size('claims') / current_setting('block_size')::bigint,
			count(distinct (ctid::text::point)[0]), count(distinct (ctid::text::point)[0]) filter (where not retired),
			pg_relation_size('claims_live') / current_setting('block_size')::bigint
		from claims`).Scan(&seed.tablePages, &seed.claimPages, &seed.livePages, &seed.indexPages); err != nil {
		t.Fatalf("read the second seed's pages: %v", err)
	}
	seeding.Close()

	meter := pgplan.New(t, "claims")
	st := meteredStore(t, dsn, meter)
	defer st.Close()
	calls := liveReadCalls(ctx, st)
	for _, key := range liveReads {
		meter.Reset()
		if err := calls[key](); err != nil {
			t.Errorf("%s on the second seed: %v", key, err)
			continue
		}
		read := meter.Statements()
		if len(read) != 1 || len(read[0].Measured) != 2 {
			t.Errorf("%s on the second seed sent %d statements that read claims, want one measured in both plan forms", key, len(read))
			continue
		}
		meter.Reset()
		if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, read[0].SQL, read[0].Args...)
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		}); err != nil {
			t.Errorf("%s's statement with no planner setting on the second seed: %v", key, err)
			continue
		}
		alone := meter.Statements()
		if len(alone) != 1 || len(alone[0].Measured) != 2 {
			t.Errorf("%s's statement with no planner setting on the second seed was not measured in both plan forms", key)
			continue
		}
		for form := range 2 {
			row := liveReadRow{key: key, read: read[0].Measured[form], alone: alone[0].Measured[form]}
			readBlocks, aloneBlocks := pgplan.SharedBlocks(t, row.read.Plan), pgplan.SharedBlocks(t, row.alone.Plan)
			if readTotal, aloneTotal := readBlocks.Hit+readBlocks.Read, aloneBlocks.Hit+aloneBlocks.Read; readTotal > aloneTotal {
				t.Errorf("%s, %s plan on the second seed: %d shared blocks a call through the function, above the %d of the same statement as PostgreSQL plans it alone",
					key, row.read.Form, readTotal, aloneTotal)
			}
			seed.rows = append(seed.rows, row)
		}
	}
	return seed
}

// The statements of the spec's Problem table and each statement whose text this change writes,
// main's and the new one, measured on a test Postgres seeded with ten times production's claims:
// shared hits, shared reads, rows read and heap rows fetched (pgplan's counters) and time a call,
// each in the plan PostgreSQL chooses; and the time this change's migration takes on that seed.
// main's statements run on main's storage and indexes, a copy of the seeded database before the
// migration, with the values the new statement was sent with (the leading ones a shorter text
// takes). It fails where a new statement's hits and reads are above main's, a Problem statement's
// are not below, or the migration takes 30 s or more (R3 of dispatch://INFRA-7786, cd-measured).
//
// The reads of the project's live claims (liveReads) plan with liveReadPageCost, and two bounds
// hold them to it, in each plan form. On that seed each reads claims through claims_live and
// scans no claim sequentially. On a second seed of the same rows, whose live claims lie on every
// page of claims (measuredSpreadSeed), each reads no more shared blocks a call through its store
// function than the same statement with the same values as PostgreSQL plans it alone, with no
// planner setting changed (measureSpreadSeed); the table's second section holds both reads and
// the second seed's pages. The first seed's stores are closed before the second is written.
// The seeds are too large for each CI run: it skips without LEGION_CLAIMS_MEASURE.
func TestClaimsStatementsAtTenTimesProduction(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_CLAIMS_MEASURE") == "" {
		t.Skip("LEGION_CLAIMS_MEASURE is unset: the run seeds 141,000 claims, too large for each CI run; set it to 1 to measure")
	}
	ctx := context.Background()
	before, beforeStore, counts := seededBeforeClaimsReads(t, measuredSeed)
	beforeStore.Close()

	migrated := pgplan.Copy(t, before)
	migrating, err := Open(ctx, migrated)
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	migrateThrough(t, migrating, claimsReadsVersion)
	took := time.Since(began)
	if _, err := migrating.pool.Exec(ctx, "analyze claims"); err != nil {
		t.Fatal(err)
	}
	migrating.Close()
	t.Logf("the migration took %s on %d claims, %d of them live", took.Round(time.Millisecond), counts[0], counts[1])
	if took >= 30*time.Second {
		t.Errorf("the migration took %s on the seed, want under 30 s", took)
	}

	nowMeter := pgplan.New(t, "claims", writesOnCopiesOf(migrated))
	nowStore := meteredStore(t, pgplan.Copy(t, migrated), nowMeter)
	mainMeter := pgplan.New(t, "claims", writesOnCopiesOf(before))
	mainStore := meteredStore(t, pgplan.Copy(t, before), mainMeter)

	records := record.NewStore()
	pods := &PodRecords{store: nowStore, project: "infra"}
	tx := func(body func(ctx context.Context, tx pgx.Tx) error) func() error {
		return func() error { return Transact(ctx, nowStore.pool, body) }
	}
	var members []string
	for i := 1; i <= 5040; i++ {
		members = append(members, "INFRA-"+strconv.Itoa(i))
	}
	roots := []string{"INFRA-1", "INFRA-201", "INFRA-401", "INFRA-601", "INFRA-801"}
	token := claim.Token("legion-infra-infra-7-implementer")
	calls := map[string]func() error{
		"internal/record Postgres.SessionClaimsTree 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			// The session of the tree's last claim in its index's order, a retired child's: the
			// Problem's read of this statement took 718 shared blocks a call, the cost of a read
			// that walks most of a tree before it finds its session.
			_, err := records.SessionClaimsTree(ctx, tx, "INFRA-1", "ses-r115704")
			return err
		}),
		"internal/record Postgres.ArchitectIssueOfSession 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := records.ArchitectIssueOfSession(ctx, tx, "INFRA-1", "ses-r115700")
			return err
		}),
		"internal/store Store.EveryClaimOfProject 1": func() error { _, err := nowStore.EveryClaimOfProject(ctx, "infra"); return err },
		"internal/record Postgres.ProjectClaims 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ProjectClaims(ctx, tx, "infra", members)
			return err
		}),
		"internal/store readIdleView 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := readIdleView(ctx, tx, "infra", "INFRA-7", nil)
			return err
		}),
		"internal/record Postgres.RoleHolders 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.RoleHolders(ctx, tx, "INFRA-7")
			return err
		}),
		"internal/record Postgres.HolderClaims 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.HolderClaims(ctx, tx, "infra")
			return err
		}),
		"internal/record Postgres.StepAgentClaims 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.StepAgentClaims(ctx, tx, "INFRA-7")
			return err
		}),
		"internal/record Postgres.ArchitectLaunches 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ArchitectLaunches(ctx, tx, "infra", roots)
			return err
		}),
		"internal/record Postgres.ArchitectServed 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := records.ArchitectServed(ctx, tx, "infra", "INFRA-1")
			return err
		}),
		"internal/record Postgres.HolderClaimsOfIssue 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.HolderClaimsOfIssue(ctx, tx, "infra", "INFRA-7")
			return err
		}),
		"internal/record Postgres.SessionOfTree 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.SessionOfTree(ctx, tx, "INFRA-1", "ses-r115704")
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
		"internal/store Store.ClaimOfProject 1": func() error { _, _, err := nowStore.ClaimOfProject(ctx, "infra", token); return err },
		"internal/store Store.ClaimOfProjectTx 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := nowStore.ClaimOfProjectTx(ctx, tx, "infra", token)
			return err
		}),
		"internal/store Store.ClaimsPage 1": func() error { _, _, err := nowStore.ClaimsPage(ctx, "infra", "", ClaimsPageLimit); return err },
		"internal/store Store.EveryClaimOfProjectTx 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := nowStore.EveryClaimOfProjectTx(ctx, tx, "infra")
			return err
		}),
		"internal/store Store.GrantClaim 1": func() error {
			_, _, err := nowStore.GrantClaim(ctx, "infra", "INFRA-7", "INFRA-1", "ses-l32")
			return err
		},
		"internal/store Store.IdlePods 1":    func() error { _, err := nowStore.IdlePods(ctx, "infra"); return err },
		"internal/store Store.IssueClaims 1": func() error { _, err := nowStore.IssueClaims(ctx, "infra", "INFRA-7"); return err },
		"internal/store Store.IssueClaimsTx 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := nowStore.IssueClaimsTx(ctx, tx, "infra", "INFRA-7")
			return err
		}),
		"internal/store Store.IssuesClaims 1": func() error {
			_, err := nowStore.IssuesClaims(ctx, "infra", []string{"INFRA-7", "INFRA-8"})
			return err
		},
		"internal/store Store.IssuesClaimsTx 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := nowStore.IssuesClaimsTx(ctx, tx, "infra", []string{"INFRA-7", "INFRA-8"})
			return err
		}),
		"internal/store Store.ReleasedOwnersWithNoBackstop 1": func() error { _, err := nowStore.ReleasedOwnersWithNoBackstop(ctx, "infra"); return err },
		"internal/store Store.TreeLiveClaims 1":               func() error { _, err := nowStore.TreeLiveClaims(ctx, "infra", "INFRA-1"); return err },
		"internal/store liveClaimsOf 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := liveClaimsOf(ctx, tx, "infra")
			return err
		}),
		"internal/store pendingTreeClaims 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := pendingTreeClaims(ctx, tx, "infra", "INFRA-1")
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
	}
	maps.Copy(calls, liveReadCalls(ctx, nowStore))
	// mainArgs is the values main's statement takes where they are not the new statement's.
	mainArgs := map[string][]any{
		"internal/record Postgres.ProjectClaims 1": {"infra"},
	}
	atMain := readStatementTexts(t, "testdata/claims-statements-at-main.txt")
	var rows []measuredRow
	// measuredNow is the statement each pair's call sent, as the run measured it, by the pair.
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
		sent := nowMeter.Statements()
		if len(sent) == 0 || len(sent[0].Measured) != 2 {
			t.Errorf("%s: the call sent no measured statement that reads claims", pair.now)
			continue
		}
		measuredNow[pair.now] = sent[0]
		mainSQL := atMain[pair.main]
		args, explicit := mainArgs[pair.now]
		if !explicit {
			args = sent[0].Args[:min(parameters(mainSQL), len(sent[0].Args))]
		}
		mainMeter.Reset()
		if err := Transact(ctx, mainStore.pool, func(ctx context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, mainSQL, args...)
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		}); err != nil {
			t.Errorf("main's %s with %v: %v", pair.main, args, err)
			continue
		}
		mainSent := mainMeter.Statements()
		if len(mainSent) != 1 || len(mainSent[0].Measured) != 2 {
			t.Errorf("main's %s was not measured", pair.main)
			continue
		}
		for form := range 2 {
			rows = append(rows, measuredRow{pair: pair, main: mainSent[0].Measured[form], now: sent[0].Measured[form]})
		}
	}
	for _, key := range slices.Sorted(maps.Keys(calls)) {
		if !slices.ContainsFunc(pairs, func(pair measuredPair) bool { return pair.now == key }) {
			t.Errorf("the run measured %s, which claims-measured.txt does not list", key)
		}
	}
	// The first bound: on the first seed each live read reads claims through claims_live.
	for _, key := range liveReads {
		statement, ok := measuredNow[key]
		if !ok {
			t.Errorf("%s was not measured on the first seed", key)
			continue
		}
		requireThroughClaimsLive(t, key, statement)
	}
	nowStore.Close()
	mainStore.Close()

	var table strings.Builder
	commit := os.Getenv("LEGION_CLAIMS_MEASURE_COMMIT")
	fmt.Fprintf(&table, "Measured at commit %s, %s, on PostgreSQL with %d claims, %d of them live; the migration took %s.\n\n",
		commit, time.Now().UTC().Format(time.RFC3339), counts[0], counts[1], took.Round(time.Millisecond))
	table.WriteString("| Pair | Statement now (main's) | Plan | Hits main → new | Reads main → new | Rows read main → new | Heap rows main → new | Workers main → new | ms main → new |\n")
	table.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	const everyClaimOfProject = "internal/store Store.EveryClaimOfProject 1"
	for _, row := range rows {
		mainBlocks, nowBlocks := pgplan.SharedBlocks(t, row.main.Plan), pgplan.SharedBlocks(t, row.now.Plan)
		main := row.pair.main
		if main == row.pair.now {
			main = "same"
		}
		fmt.Fprintf(&table, "| %s | %s (%s) | %s | %d → %d | %d → %d | %d → %d | %d → %d | %d → %d | %.3f → %.3f |\n",
			row.pair.kind, strings.TrimPrefix(row.pair.now, "internal/"), strings.TrimPrefix(main, "internal/"), row.now.Form,
			mainBlocks.Hit, nowBlocks.Hit, mainBlocks.Read, nowBlocks.Read, row.main.RowsRead, row.now.RowsRead,
			row.main.HeapRowsFetched, row.now.HeapRowsFetched, row.main.Workers, row.now.Workers,
			row.main.ExecutionTime, row.now.ExecutionTime)
		mainTotal, nowTotal := mainBlocks.Hit+mainBlocks.Read, nowBlocks.Hit+nowBlocks.Read
		if nowTotal > mainTotal {
			t.Errorf("%s, %s plan: %d shared blocks a call, above main's %d", row.pair.now, row.now.Form, nowTotal, mainTotal)
		}
		// The read of every claim of the project answers what main's whole read answered, and the
		// seed holds one project's claims, as legion_infra holds almost only INFRA's: it is held to
		// main's count like every other new statement, not below it. The Problem row it stands for
		// is below main's through the reads its other callers now make (the live claims, one
		// issue's, one tree's), each its own pair.
		if row.pair.kind == "problem" && row.pair.now != everyClaimOfProject && nowTotal >= mainTotal {
			t.Errorf("%s, %s plan: %d shared blocks a call, not below main's %d", row.pair.now, row.now.Form, nowTotal, mainTotal)
		}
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

	spread := measureSpreadSeed(t)
	fmt.Fprintf(&table, "\nThe second seed holds %d claims, %d of them live, inserted so that four or five retired claims stand between two live ones: "+
		"the table claims holds %d heap pages, %d of them holding a claim and %d a live claim, and claims_live %d pages. "+
		"Each live read sent through its store function (random_page_cost %s in a savepoint of its transaction), "+
		"beside the same statement with the same values sent with no planner setting changed:\n\n",
		spread.counts[0], spread.counts[1], spread.tablePages, spread.claimPages, spread.livePages, spread.indexPages, liveReadPageCost)
	table.WriteString("| Read | Plan | Hits function → no setting | Reads function → no setting | Hits + reads function → no setting | Rows read function → no setting | Workers function → no setting | ms function → no setting |\n")
	table.WriteString("| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, row := range spread.rows {
		read, alone := pgplan.SharedBlocks(t, row.read.Plan), pgplan.SharedBlocks(t, row.alone.Plan)
		fmt.Fprintf(&table, "| %s | %s | %d → %d | %d → %d | %d → %d | %d → %d | %d → %d | %.3f → %.3f |\n",
			strings.TrimPrefix(row.key, "internal/"), row.read.Form, read.Hit, alone.Hit, read.Read, alone.Read,
			read.Hit+read.Read, alone.Hit+alone.Read, row.read.RowsRead, row.alone.RowsRead,
			row.read.Workers, row.alone.Workers, row.read.ExecutionTime, row.alone.ExecutionTime)
	}
}
