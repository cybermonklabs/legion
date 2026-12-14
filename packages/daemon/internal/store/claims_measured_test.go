package store

//ci:reads packages/daemon/**/*.go TestTheMeasuredPairsCoverTheProblemAndEveryChangedStatement walks every non-test .go file under packages/daemon (../..)
//ci:reads packages/daemon/**/*.go TestClaimsStatementsAtTenTimesProduction walks every non-test .go file under packages/daemon (../..)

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
	"github.com/sjawhar/legion/daemon/internal/testpg/claimseed"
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

// readStatementTexts reads a dump of the inventory's walk (claims-statements-at-main.txt): each
// statement's line and its texts, a line of the dump for each.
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

// sameTexts is whether a and b hold the same texts, in whatever order.
func sameTexts(a, b []string) bool {
	return slices.Equal(slices.Compact(slices.Sorted(slices.Values(a))), slices.Compact(slices.Sorted(slices.Values(b))))
}

// measurementInventory keeps the kinds beside the marks: an online build has a duration, not a
// read plan, so it takes no measured pair even when its text is new.
func measurementInventory(t *testing.T) map[string]inventoryLine {
	t.Helper()
	inventory := map[string]inventoryLine{}
	for _, line := range readInventory(t) {
		inventory[line.key] = line
	}
	return inventory
}

// problemIdentifiers is the identifiers, in production's pg_stat_statements and Query Insights, of
// the problem statements, StepAgentClaims' Query Insights hash among them.
// IdlePods' hash there, 9999958406425664616, identifies its moved pair instead: its text is the
// merge base's, so no cost bar against that base holds it here. Its bar against 0aa49c56 on a table
// of production's shape is TestIdlePodsAndStepAgentClaimsOnATableOfProductionsShape's.
var problemIdentifiers = []string{
	"1107445273577531898", "-6680175974217491167", "4833663105834479403", "-4304069063966398636",
	"2006726308036502224", "8360108939776936437", "7392393869661768958", "6678610108224746173",
	"4177907504417738789", "-7370851940219361051", "-6829529945453213513", "14472854203231443478",
}

// movedReads need a measured pair even when moving into liveRead changes no statement text.
var movedReads = []string{"internal/store Store.IdlePods 1"}

// measuredFailures checks the problem identifiers, moved reads, statement texts and inventory marks.
// Online index builds have a duration instead of a read plan and need no pair.
func measuredFailures(pairs []measuredPair, now, atMain map[string][]string, inventory map[string]inventoryLine, moved []string) []string {
	var failures []string
	paired := map[string]bool{}
	movedPaired := map[string]bool{}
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
			if !inventory[pair.now].changed {
				failures = append(failures, fmt.Sprintf("the pair of %s is marked changed, and the inventory does not mark the statement changed", pair.now))
			}
		case "moved":
			movedPaired[pair.now] = true
		}
	}
	for _, id := range problemIdentifiers {
		if !identified[id] {
			failures = append(failures, fmt.Sprintf("no problem pair names the Problem table's %s", id))
		}
	}
	for _, key := range moved {
		if !movedPaired[key] {
			failures = append(failures, fmt.Sprintf("%s moves into or out of liveRead's planner setting, and claims-measured.txt holds no moved pair of it", key))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(now)) {
		if inventory[key].kind == "index-build" {
			continue
		}
		mainTexts, atMainToo := atMain[key]
		changed := !atMainToo || !sameTexts(mainTexts, now[key])
		switch {
		case changed && !inventory[key].changed:
			failures = append(failures, fmt.Sprintf("%s's texts differ from main's, or are new, and the inventory does not mark it changed", key))
		case !changed && inventory[key].changed:
			failures = append(failures, fmt.Sprintf("%s is marked changed, and its texts are main's", key))
		case changed && !paired[key]:
			failures = append(failures, fmt.Sprintf("%s's texts are this change's, and claims-measured.txt holds no pair of it", key))
		}
	}
	return failures
}

// claims-measured.txt pairs every problem identifier, every moved read and every statement whose
// texts this change writes. The walk's texts beside the snapshot determine which statements
// changed; the inventory's marks must agree. Online index builds are exempt from pairing because
// their times are recorded instead.
//
// testdata/claims-statements-at-main.txt holds each statement text of the pull request's merge
// base, main 47db61791228a58a99b917bcb3a630bedf5d3ede. Regenerate it with the head's walk:
// `go test ./internal/textcheck/ -run '^TestEveryStatementThatReadsClaimsIsInTheInventory$'
// -args -root=<the merge base's packages/daemon> -dump-statements=<file>`. Unpack that tree outside
// the workspace beside its go.work, packages/envoy and tools, which the walk's go list loads.
// A walk that fails only on claimwalk.UnreadUses still writes the whole dump and logs those uses;
// any other failure writes no file. This is evidence for this change's measurement, not a lasting
// rule: main moves on, and a later change that measures writes the file again.
func TestTheMeasuredPairsCoverTheProblemAndEveryChangedStatement(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_CLAIMS_MEASURE") == "" {
		t.Skip("LEGION_CLAIMS_MEASURE is unset: the pairs hold this change's statements to main's texts at its merge base, evidence for its measurement and not a lasting rule; set it to 1 to check them beside the measurement")
	}
	result, err := claimwalk.Walk("../..", "claims")
	if err != nil {
		t.Fatal(err)
	}
	now := map[string][]string{}
	for _, statement := range result.Statements {
		now[statement.Key()] = append(now[statement.Key()], statement.Text)
	}
	atMain := readStatementTexts(t, "testdata/claims-statements-at-main.txt")
	pairs, inventory := readMeasuredPairs(t), measurementInventory(t)
	for _, failure := range measuredFailures(pairs, now, atMain, inventory, movedReads) {
		t.Error(failure)
	}

	const released = "internal/store ReleasedClaimsOf 1"
	planted := maps.Clone(now)
	planted[released] = append(slices.Clone(now[released]), now[released][0]+" and true")
	if failures := strings.Join(measuredFailures(pairs, planted, atMain, inventory, movedReads), "\n"); !strings.Contains(failures, "ReleasedClaimsOf 1's texts differ") {
		t.Errorf("a text planted beside a statement's own, whose mark stays, passes:\n%s", failures)
	}
	const step = "internal/record Postgres.StepAgentClaims 1"
	unpaired := slices.DeleteFunc(slices.Clone(pairs), func(pair measuredPair) bool { return pair.now == step })
	if failures := strings.Join(measuredFailures(unpaired, now, atMain, inventory, movedReads), "\n"); !strings.Contains(failures, step+"'s texts are this change's") {
		t.Errorf("a marked statement with no pair passes:\n%s", failures)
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

func TestTheMeasuredPairRulesKeepBuildsOutAndMovedReadsIn(t *testing.T) {
	t.Parallel()
	const step = "internal/record Postgres.StepAgentClaims 1"
	const idle = "internal/store Store.IdlePods 1"
	const build = "internal/store Store.BuildClaimIndexes 1"
	identifiers := "1107445273577531898 -6680175974217491167 4833663105834479403 -4304069063966398636 2006726308036502224 8360108939776936437 7392393869661768958 6678610108224746173 4177907504417738789 -7370851940219361051 -6829529945453213513 14472854203231443478"
	pairs := []measuredPair{{kind: "problem", now: step, main: step, identifiers: identifiers}, {kind: "moved", now: idle, main: idle}}
	now := map[string][]string{step: {"new"}, idle: {"same"}, build: {"create index concurrently claims_architect on claims (tree)"}}
	base := map[string][]string{step: {"old"}, idle: {"same"}}
	inventory := map[string]inventoryLine{step: {changed: true, kind: "issue-architects"}, idle: {kind: "live"}, build: {kind: "index-build"}}
	check := func(pairs []measuredPair, inventory map[string]inventoryLine, moved []string, want string) {
		t.Helper()
		failures := strings.Join(measuredFailures(pairs, now, base, inventory, moved), "\n")
		if want == "" && failures != "" || want != "" && !strings.Contains(failures, want) {
			t.Errorf("pair failures = %q; want %q", failures, want)
		}
	}
	check(pairs, inventory, []string{idle}, "")
	markedBuild := maps.Clone(inventory)
	markedBuild[build] = inventoryLine{kind: "index-build", changed: true}
	check(pairs, markedBuild, []string{idle}, "")
	token := maps.Clone(inventory)
	token[build] = inventoryLine{kind: "token"}
	check(pairs, token, []string{idle}, "Store.BuildClaimIndexes 1's texts differ")
	check(pairs[1:], inventory, []string{idle}, "StepAgentClaims 1's texts are this change's")
	check(pairs[:1], inventory, []string{idle}, "no moved pair")
	check(pairs, inventory, []string{"internal/store MissingLiveRead 1"}, "no moved pair")
	changed := append(slices.Clone(pairs), measuredPair{kind: "changed", now: idle, main: idle})
	check(changed, inventory, []string{idle}, "the inventory does not mark the statement changed")
	unidentified := slices.Clone(pairs)
	unidentified[0].identifiers = ""
	check(unidentified, inventory, []string{idle}, "no problem pair")
}

// measuredSeed writes ten times production's claims of project alpha: 141,000 claims, 25,200 of
// them live (5,040 issues of five roles each, ALPHA-1 to ALPHA-5040) and 115,800 retired (23,160
// closed issues, ALPHA-10001 to ALPHA-33160), under 26 trees (roots ALPHA-1, ALPHA-201, …,
// ALPHA-5001), each holding about 200 live issues and 890 closed ones, as a production tree holds
// the retired claims of its closed children; a pending delivery for about every fifth live claim,
// the issues rows of the live issues, 50 slots, and each claim's failure padded with 256 characters
// of digests, so the rows
// take about the room production's whole-table read of claims took, 14,052 rows in 6,399 shared
// blocks (a reference for the workload, not a measure of a row's width).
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

// liveReads are the reads of the project's live claims, each by its inventory line: the reads that
// plan with liveReadPageCost (claims.go).
var liveReads = []string{"internal/store Store.IdlePods 1", "internal/store Store.LiveClaimsTx 1", "internal/store Store.RecordClaimsTx 1"}

// liveReadCalls is a call of each of liveReads through st, by its inventory line, on the seeds'
// project, alpha. LiveClaimsTx's statement is sent through LiveClaims, the read the minute sweeps
// and the pod update request make, which runs LiveClaimsTx in a read-only transaction of its own.
func liveReadCalls(ctx context.Context, st *Store) map[string]func() error {
	tx := func(body func(ctx context.Context, tx pgx.Tx) error) func() error {
		return func() error { return Transact(ctx, st.pool, body) }
	}
	return map[string]func() error{
		"internal/store Store.IdlePods 1":     func() error { _, err := st.IdlePods(ctx, "alpha"); return err },
		"internal/store Store.LiveClaimsTx 1": func() error { _, err := st.LiveClaims(ctx, "alpha"); return err },
		"internal/store Store.RecordClaimsTx 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := st.RecordClaimsTx(ctx, tx, "alpha", []string{"ALPHA-7", "ALPHA-1"})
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
			if _, err := tx.Exec(ctx, "set local random_page_cost = "+liveReadPageCost, simple); err != nil {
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

func writeSpreadTable(t *testing.T, table *strings.Builder, seed spreadSeed) {
	t.Helper()
	fmt.Fprintf(table, "\nSecond seed: %d claims, %d live. Setting = random_page_cost %s; alone changes no planner setting. "+
		"Each side is one cached execution after a warm execution, forced statistics flush and commit; a fresh sampling snapshot has track_counts off. "+
		"Every null interval has zero changes and pg_stat_activity lists only those two connections. "+
		"Each user table's heap, TOAST and index deltas equal its plan nodes less their children, workers included. "+
		"Unlisted relations have zero block accesses.\n\n", seed.counts[0], seed.counts[1], liveReadPageCost)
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

// Each problem pair and moved read is recorded beside the merge base, on its schema. Only a
// statement the inventory marks changed has a cost bar against that base: at this head,
// StepAgentClaims must read fewer shared blocks. EveryClaimOfProjectTx also has serial rows
// without a bar, because this change leaves its text alone.
//
// The base has every migration except claims_without_deduplication. The head applies that
// migration under 30 s, then times BuildClaimIndexes separately, with no duration bound.
// Each liveRead uses claims_live on the first seed. The second seed, whose every occupied heap
// page holds a live claim, counts one execution per side and plan form, checks its four
// per-relation bounds and rejects the token-ordered control's extra heap work.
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
	// The standalone whole-project read sends EveryClaimOfProjectTx in its own transaction, as
	// the boot and whole-state callers do.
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
		"internal/store readIdleView 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := readIdleView(ctx, tx, "alpha", "ALPHA-7", nil)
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
	}
	maps.Copy(calls, liveReadCalls(ctx, nowStore))
	walked, err := claimwalk.Walk("../..", "claims")
	if err != nil {
		t.Fatal(err)
	}
	nowMatcher := walked.Matcher()
	atMain := readStatementTexts(t, "testdata/claims-statements-at-main.txt")
	var rows []measuredRow
	const everyClaimOfProject = "internal/store Store.EveryClaimOfProjectTx 1"
	// measuredNow is the statement each pair's call sent, as the run measured it, by the pair.
	measuredNow := map[string]*pgplan.Statement{}
	pairs := readMeasuredPairs(t)
	inventory := measurementInventory(t)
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
		if inventory[pair.now].changed && !slices.ContainsFunc(nowMatcher.Match(sent[0].SQL), func(statement claimwalk.Statement) bool {
			return statement.Key() == pair.now && !slices.Contains(atMain[pair.now], statement.Text)
		}) {
			t.Errorf("%s: the call sent no text of it that main's texts of it lack, so the run would measure a form main sent:\n%s", pair.now, sent[0].SQL)
			continue
		}
		mainTexts := atMain[pair.main]
		if len(mainTexts) != 1 || claimwalk.Unread.MatchString(mainTexts[0]) {
			t.Errorf("main's %s needs one readable text, got %q", pair.main, mainTexts)
			continue
		}
		if parameters(mainTexts[0]) != len(sent[0].Args) {
			t.Errorf("main's %s takes %d parameters, the head sent %d", pair.main, parameters(mainTexts[0]), len(sent[0].Args))
			continue
		}
		mainMeter.Reset()
		if _, err := ReadOnly(ctx, mainStore.pool, "measure the base's statement", func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
			_, err := tx.Exec(ctx, mainTexts[0], sent[0].Args...)
			return struct{}{}, err
		}); err != nil {
			t.Errorf("main's %s: %v", pair.main, err)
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
		if pair.now == everyClaimOfProject {
			settings := map[string]string{"max_parallel_workers_per_gather": "0"}
			for _, form := range []pgplan.Form{pgplan.Generic, pgplan.Custom} {
				mainSerial, err := mainMeter.MeasureWith(ctx, mainStore.pool.pool, mainSent[0], form, settings)
				if err != nil {
					t.Errorf("main's %s, %s plan with no workers: %v", pair.main, form, err)
					continue
				}
				nowSerial, err := nowMeter.MeasureWith(ctx, nowStore.pool.pool, sent[0], form, settings)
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
	// The first bound: on the first seed each live read reads claims through claims_live.
	for _, key := range liveReads {
		statement := measuredNow[key]
		if statement == nil {
			nowMeter.Reset()
			if err := calls[key](); err != nil {
				t.Fatalf("%s on the first seed: %v", key, err)
			}
			sent := nowMeter.Statements()
			if len(sent) != 1 || len(sent[0].Measured) != 2 {
				t.Fatalf("%s on the first seed was not measured in both forms", key)
			}
			statement = sent[0]
		}
		requireThroughClaimsLive(t, key, statement)
	}
	nowStore.Close()
	mainStore.Close()

	var table strings.Builder
	commit := os.Getenv("LEGION_CLAIMS_MEASURE_COMMIT")
	fmt.Fprintf(&table, "Measured at commit %s, %s. Main is merge base 47db61791228a58a99b917bcb3a630bedf5d3ede. "+
		"The seed holds %d claims, %d live; claims_without_deduplication took %s (under 30 s required), "+
		"and the online build of claims_architect %s (recorded, no duration bound). Heap pages main → head: %d → %d, growth %d.\n\n",
		commit, time.Now().UTC().Format(time.RFC3339), counts[0], counts[1], took, buildTime, mainPages, migratedPages, growth)
	table.WriteString(measuredProduction)
	table.WriteString("\nOnly inventory-marked statements have a bar against main: StepAgentClaims below main; all other pairs, the moved IdlePods and the serial whole-project rows are recorded without that bar.\n\n")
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
		if !inventory[row.pair.now].changed || row.pair.now == everyClaimOfProject && !row.noWorkers {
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
