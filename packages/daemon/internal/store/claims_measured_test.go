package store

//ci:reads packages/daemon/**/*.go TestTheMeasuredPairsCoverTheProblemAndEveryChangedStatement walks every non-test .go file under packages/daemon (../..)
//ci:reads packages/daemon/**/*.go TestClaimsStatementsAtTenTimesProduction walks every non-test .go file under packages/daemon (../..)

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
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
		if len(fields) < 3 || (fields[0] != "problem" && fields[0] != "changed" && fields[0] != "same" && fields[0] != "removed") {
			t.Fatalf("claims-measured.txt's line %q is not `problem|changed|same|removed<TAB>now<TAB>main[<TAB>identifiers]`", line)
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

// readInventoryMarks is each line of claims-statements.txt and whether it is marked changed.
func readInventoryMarks(t *testing.T) map[string]bool {
	t.Helper()
	marks := map[string]bool{}
	for _, line := range readInventory(t) {
		marks[line.key] = line.changed
	}
	return marks
}

// problemIdentifiers is the identifiers, in production's pg_stat_statements and Query Insights, of
// the problem statements, the reads of claims that took the most statement time there: each must
// name a problem pair of claims-measured.txt.
var problemIdentifiers = []string{
	"1107445273577531898", "-6680175974217491167", "4833663105834479403", "-4304069063966398636",
	"2006726308036502224", "8360108939776936437", "7392393869661768958", "6678610108224746173",
	"4177907504417738789", "-7370851940219361051", "-6829529945453213513",
}

// measuredFailures is each way the pairs fail to cover the problem statements (problemIdentifiers)
// and every statement whose texts this change wrote: now and atMain are each statement's texts now
// and at main, marks the inventory's changed marks. A statement changed where its set of texts
// differs from main's, or main has none.
func measuredFailures(pairs []measuredPair, now, atMain map[string][]string, marks map[string]bool) []string {
	var failures []string
	paired := map[string]bool{}
	identified := map[string]bool{}
	for _, pair := range pairs {
		if pair.kind == "removed" {
			if pair.now != "-" {
				failures = append(failures, fmt.Sprintf("removed pair %s must have no current statement", pair.main))
			}
			old, exists := atMain[pair.main]
			if !exists || len(old) == 0 {
				failures = append(failures, fmt.Sprintf("removed pair names missing baseline %s", pair.main))
			}
			for key, texts := range now {
				for _, text := range old {
					if slices.Contains(texts, text) {
						failures = append(failures, fmt.Sprintf("removed baseline %s is still sent by %s", pair.main, key))
					}
				}
			}
			for _, id := range problemIdentifiers {
				if strings.Contains(pair.identifiers, id) {
					identified[id] = true
				}
			}
			continue
		}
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
		case "same":
			if marks[pair.now] || !sameTexts(now[pair.now], atMain[pair.main]) {
				failures = append(failures, fmt.Sprintf("the pair of %s is marked same but its texts differ from the baseline", pair.now))
			}
		}
	}
	for _, id := range problemIdentifiers {
		if !identified[id] {
			failures = append(failures, fmt.Sprintf("no problem pair names the Problem table's %s", id))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(now)) {
		mainTexts, atMainToo := atMain[key]
		changed := !atMainToo || !sameTexts(mainTexts, now[key])
		switch {
		case changed && !marks[key]:
			failures = append(failures, fmt.Sprintf("%s's texts differ from main's, or are new, and the inventory does not mark it changed", key))
		case !changed && marks[key]:
			failures = append(failures, fmt.Sprintf("%s is marked changed, and its texts are main's", key))
		case changed && !paired[key]:
			failures = append(failures, fmt.Sprintf("%s's texts are this change's, and claims-measured.txt holds no pair of it", key))
		}
	}
	return failures
}

// claims-measured.txt holds each problem statement and each statement this change writes; a same
// pair may also retain a comparison against the integration base.
// Whether a statement changed is read from its texts now (the inventory's walk) beside its
// texts at main (claims-statements-at-main.txt), not from the inventory's marks alone, and the
// marks agree with it. A statement whose texts changed while its mark did not, a text added
// beside a statement's own included, and a marked statement with no pair, each fail it.
//
// testdata/claims-statements-at-main.txt holds the original measurement's texts at
// b989e76d937d51eca866286031f578c1ac000505, except these texts captured at integration base
// abc7d87cc989: PausePodHoldsSince, ConfirmPodRelease, PausePodHoldOf, confirmationHolds,
// readIdleView 4 and recordDecline 1–4. To regenerate the file, first dump the original set with
// historical walker a68109f6b4d313c483be319289e8779be8dfbdee, with maxCombinations raised from 64
// to 1024, then replace those named records with a dump from the integration-base checkout. For
// each dump, run `go test ./internal/textcheck/ -run '^TestEveryStatementThatReadsClaimsIsInTheInventory$'
// -args -root=<checkout's packages/daemon> -dump-statements=<file>`. The current walk refuses the
// original source's untyped package string variables; use the historical walker for that dump.
// Where that walk fails only on claims text read into no statement (claimwalk.UnreadUses), the
// dump is still written, whole, and logs each unread use. Any other failure writes no file.
// So the test is evidence for that change's measurement, not a lasting rule: main moves on, and
// a later change that measures writes the file again. It runs beside the measurement and skips
// without LEGION_CLAIMS_MEASURE, as TestClaimsStatementsAtTenTimesProduction does.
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
	pairs, marks := readMeasuredPairs(t), readInventoryMarks(t)
	for _, failure := range measuredFailures(pairs, now, atMain, marks) {
		t.Error(failure)
	}

	const released = "internal/store ReleasedClaimsOf 1"
	planted := maps.Clone(now)
	planted[released] = append(slices.Clone(now[released]), now[released][0]+" and true")
	if failures := strings.Join(measuredFailures(pairs, planted, atMain, marks), "\n"); !strings.Contains(failures, "ReleasedClaimsOf 1's texts differ") {
		t.Errorf("a text planted beside a statement's own, whose mark stays, passes:\n%s", failures)
	}
	unpaired := slices.DeleteFunc(slices.Clone(pairs), func(pair measuredPair) bool { return pair.now == "internal/store Store.IdlePods 1" })
	if failures := strings.Join(measuredFailures(unpaired, now, atMain, marks), "\n"); !strings.Contains(failures, "Store.IdlePods 1's texts are this change's") {
		t.Errorf("a marked statement with no pair passes:\n%s", failures)
	}
	const pause = "internal/store Store.PausePodHoldsSince 1"
	changedPause := maps.Clone(now)
	changedPause[pause] = append(slices.Clone(now[pause]), "select 1 from claims")
	if failures := strings.Join(measuredFailures(pairs, changedPause, atMain, marks), "\n"); !strings.Contains(failures, "marked same but its texts differ") {
		t.Errorf("a changed statement in a same pair passes:\n%s", failures)
	}
}

const measuredClaimToken = "legion-alpha-alpha-7-implementer"

// measuredBootToken's claim holds measuredBootHash, the seeds' one boot-token hash, from the
// insert that writes it (measuredBootHashSQL). An update after the insert would find the seed's
// pages full and move that row to the end of claims, and the vacuum full that follows would then
// pack every later row one place earlier, so the live reads would take other pages.
const measuredBootToken = "legion-alpha-alpha-8-architect"
const measuredBootHash = "measured-boot-token-hash"

// measuredBootHashSQL is the boot_token_hash a seed's insert writes for a live claim:
// measuredBootHash on measuredBootToken's claim, null on every other.
const measuredBootHashSQL = `case when format('legion-alpha-alpha-%s-%s', i, r.role) = '` + measuredBootToken + `' then '` + measuredBootHash + `'::bytea end`

// measuredSeed writes ten times production's claims of project alpha: 141,000 claims, 25,200 of
// them live (5,040 issues of five roles each, ALPHA-1 to ALPHA-5040) and 115,800 retired (23,160
// closed issues, ALPHA-10001 to ALPHA-33160), under 26 trees (roots ALPHA-1, ALPHA-201, …,
// ALPHA-5001), each holding about 200 live issues and 890 closed ones, as a production tree holds
// the retired claims of its closed children; a pending delivery for about every fifth live claim,
// the issues rows of the live issues, 50 slots, a pause pod hold over each issue holding a slot
// (measuredSeedHolds), and each claim's failure padded with 256 characters of digests, so the rows
// take about the room production's whole-table read of claims took, 14,052 rows in 6,399 shared
// blocks (a reference for the workload, not a measure of a row's width).
const measuredSeed = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, boot_token_hash)
select format('legion-alpha-alpha-%s-%s', i, r.role), 'alpha', 'ALPHA-' || ((i - 1) / 200 * 200 + 1), 'ALPHA-' || i, r.role, 1,
	'ses-l' || n, '', (array['working', 'idle', 'suspended', 'launching', 'ready'])[n % 5 + 1],
	md5(n::text) || md5(n::text || 'a') || md5(n::text || 'b') || md5(n::text || 'c') || md5(n::text || 'd') ||
	md5(n::text || 'e') || md5(n::text || 'f') || md5(n::text || 'g'), 0, 0, 0, 0, 1, ` + measuredBootHashSQL + `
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
` + measuredSeedHolds + measuredSeedRest

// measuredSeedHolds writes a pause of project ALPHA that ended, and a hold of it that stands over
// the pod of each issue holding a slot, ALPHA-1 to ALPHA-50: the holds Store.PausePodHoldsSince
// reads, for each of which it probes the claims of the hold's issue. The pause has ended, so no
// read that asks whether the project is paused answers otherwise for these rows, and no other
// statement the run measures reads either table.
const measuredSeedHolds = `with pause as (
	insert into project_pauses (project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
	values ('ALPHA', now() - interval '2 hours', 'operator', 'a measured pause', now() - interval '1 hour', 'operator', '')
	returning id, project)
insert into project_pause_pod_holds (pause_id, project, issue, held_at)
select pause.id, pause.project, 'ALPHA-' || i, now() - interval '2 hours' from pause, generate_series(1, 50) as i;
`

// measuredSpreadSeed writes measuredSeed's rows, its claims in one statement ordered by each claim's
// place within its own kind, (n + 0.5) / 25200 for the nth live claim and (n + 0.5) / 115800 for
// the nth retired one, so four or five retired claims stand between two live ones and, once the
// pages keep the room the test leaves them (fillfactor 70), every page of claims holds a live
// claim: the table PostgreSQL's cost model supposes when it plans a read of the live claims, on
// which a read through claims_live saves least.
const measuredSpreadSeed = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, boot_token_hash)
select token, project, tree, issue, role, generation, session, session_file, state,
	failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, boot_token_hash
from (
	select format('legion-alpha-alpha-%s-%s', i, r.role), 'alpha', 'ALPHA-' || ((i - 1) / 200 * 200 + 1), 'ALPHA-' || i, r.role, 1,
		'ses-l' || n, '', (array['working', 'idle', 'suspended', 'launching', 'ready'])[n % 5 + 1],
		md5(n::text) || md5(n::text || 'a') || md5(n::text || 'b') || md5(n::text || 'c') || md5(n::text || 'd') ||
		md5(n::text || 'e') || md5(n::text || 'f') || md5(n::text || 'g'), 0, 0, 0, 0, 1, ` + measuredBootHashSQL + `, (n + 0.5) / 25200
	from generate_series(0, 25199) as n,
		lateral (select n / 5 + 1 as i, (array['architect', 'planner', 'implementer', 'tester', 'reviewer'])[n % 5 + 1] as role) as r
	union all
	select format('legion-alpha-alpha-%s-%s', i, r.role), 'alpha', 'ALPHA-' || ((i - 10001) % 26 * 200 + 1), 'ALPHA-' || i, r.role, 1,
		'ses-r' || n, '', 'retired',
		md5(n::text) || md5(n::text || 'a') || md5(n::text || 'b') || md5(n::text || 'c') || md5(n::text || 'd') ||
		md5(n::text || 'e') || md5(n::text || 'f') || md5(n::text || 'g'), 0, 0, 0, 0, 1, null::bytea, (n + 0.5) / 115800
	from generate_series(0, 115799) as n,
		lateral (select n / 5 + 10001 as i, (array['architect', 'planner', 'implementer', 'tester', 'reviewer'])[n % 5 + 1] as role) as r
) as seeded (token, project, tree, issue, role, generation, session, session_file, state,
	failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, boot_token_hash, place)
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

// pinnedPauseHoldBaseline selects the pinned whole-project variant, never the current Go builder.
func pinnedPauseHoldBaseline(texts []string) (string, error) {
	var selected string
	for _, text := range texts {
		if parameters(text) != 4 || !strings.Contains(text, "from project_pause_pod_holds h ") {
			continue
		}
		if selected != "" {
			return "", errors.New("the pinned pause baseline has more than one project-wide statement")
		}
		selected = text
	}
	if selected == "" || claimwalk.Unread.MatchString(selected) || !strings.Contains(selected, "oc.token = owed.claim") || strings.Contains(selected, "oc.role = owed.role") {
		return "", errors.New("the pinned pause baseline has no readable project-wide statement at the recorded integration base")
	}
	return selected, nil
}

// seededBeforeClaimsReads is a database migrated through every embedded migration but claims_reads
// (beforeClaimsReads) holding seed, a store on it, and how many claims it holds and how many of
// those are live. The pages of claims keep the free room a production table's updates leave, so a
// claim's write stays HOT as a turn's does there, before the migration and after it alike. analyze
// reads every claim, as it reads production's 14,052 at the default target: it samples 300 rows
// for each unit of the largest statistics target of a table's columns, and failure, which no
// statement filters on, takes 1000, so 300,000 rows, while token keeps the default. So main's copy
// and the migrated one, which the migration's analyze reads again, plan from the same statistics;
// from a sample of 30,000 rows the read of every claim planned an index scan on one copy, 37,700
// shared blocks a call, and a sequential scan on the other, 18,000.
//
// Before the seed's vacuum full and analyze it sets every table of the database, as that
// database's catalog lists them, out of autovacuum's reach, with its TOAST table
// (withoutAutovacuum), so no autovacuum worker vacuums or analyzes one during the run: a vacuum
// would set visibility map bits, and an analyze replace statistics, on one copy and not the
// other. The copies pgplan.Copy makes with this database as their template keep the options, and
// so does the migration's rewrite of claims. An autovacuum worker can still connect to the
// database; pgplan's meter leaves it out of the backends that fail a parallel measurement.
func seededBeforeClaimsReads(t *testing.T, seed string) (string, *Store, [2]int, []measuredClaimPage) {
	t.Helper()
	ctx := context.Background()
	dsn, st := beforeClaimsReads(t)
	if _, err := st.pool.Exec(ctx, seed); err != nil {
		t.Fatalf("seed ten times production's claims: %v", err)
	}
	var booted []string
	rows, err := st.pool.Query(ctx, "select token from claims where boot_token_hash is not null")
	if err == nil {
		booted, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatalf("read the seed's boot-token hashes: %v", err)
	}
	if len(booted) != 1 || booted[0] != measuredBootToken {
		t.Fatalf("the seed's claims holding a boot-token hash are %v, want only %s", booted, measuredBootToken)
	}
	for _, statement := range []string{withoutAutovacuum, "alter table claims set (fillfactor = 70)", "vacuum full claims",
		"alter table claims alter column failure set statistics 1000"} {
		if _, err := st.pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	visibility := requireVacuumMeasuredClaims(t, st)
	var counts [2]int
	if err := st.pool.QueryRow(ctx, "select count(*), count(*) filter (where state <> 'retired') from claims").Scan(&counts[0], &counts[1]); err != nil {
		t.Fatal(err)
	}
	if counts[0] < 141000 || counts[1] < 25200 {
		t.Fatalf("the seed holds %d claims, %d of them live; want at least 141,000 and 25,200", counts[0], counts[1])
	}
	return dsn, st, counts, visibility
}

// measuredClaimsVisibility reads the visibility bit of each occupied heap block.
func measuredClaimsVisibility(ctx context.Context, st *Store) ([]measuredClaimPage, error) {
	rows, err := st.pool.Query(ctx, `select occupied.block, coalesce(v.all_visible, false)
		from (select distinct (ctid::text::point)[0]::bigint as block from claims) occupied
		left join pg_visibility_map('claims'::regclass) v on v.blkno = occupied.block
		order by occupied.block`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pages []measuredClaimPage
	for rows.Next() {
		var page measuredClaimPage
		if err := rows.Scan(&page.block, &page.allVisible); err != nil {
			return nil, err
		}
		pages = append(pages, page)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(pages) == 0 {
		return nil, errors.New("claims has no occupied pages")
	}
	return pages, nil
}

// vacuumMeasuredClaims records the occupied pages after the fixture's vacuum.
func vacuumMeasuredClaims(ctx context.Context, st *Store) ([]measuredClaimPage, error) {
	if _, err := st.pool.Exec(ctx, "create extension if not exists pg_visibility"); err != nil {
		return nil, fmt.Errorf("install visibility inspector in the test database: %w", err)
	}
	if _, err := st.pool.Exec(ctx, "vacuum (analyze) claims"); err != nil {
		return nil, fmt.Errorf("vacuum measured claims: %w", err)
	}
	return measuredClaimsVisibility(ctx, st)
}

func requireVacuumMeasuredClaims(t *testing.T, st *Store) []measuredClaimPage {
	t.Helper()
	pages, err := vacuumMeasuredClaims(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("claims page visibility after vacuum: %s", describeMeasuredClaimPages(pages))
	return pages
}

func requireSameMeasuredClaimPages(t testing.TB, label string, base, head []measuredClaimPage) {
	t.Helper()
	if !sameMeasuredClaimPages(base, head) {
		t.Fatalf("%s: claims visibility differs: base %s; head %s",
			label, describeMeasuredClaimPages(base), describeMeasuredClaimPages(head))
	}
}

func readMeasuredClaimPages(t testing.TB, dsn string) []measuredClaimPage {
	t.Helper()
	st, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	pages, err := measuredClaimsVisibility(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	return pages
}

func writesOnMatchingCopies(template string, expected []measuredClaimPage, checked *atomic.Int64) pgplan.Option {
	return pgplan.WritesOn(func(t testing.TB) *pgxpool.Pool {
		dsn := pgplan.Copy(t, template)
		requireSameMeasuredClaimPages(t, "write measurement copy", expected, readMeasuredClaimPages(t, dsn))
		checked.Add(1)
		config, err := PoolConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		pool, err := pgxpool.NewWithConfig(context.Background(), config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	})
}

// withoutAutovacuum sets autovacuum_enabled = false on every table and materialized view of the
// database it runs in, as that database's catalog lists them, and toast.autovacuum_enabled = false,
// which PostgreSQL sets on the relation's TOAST table and takes and ignores where it has none.
const withoutAutovacuum = `do $$
declare
	relation regclass;
begin
	for relation in select c.oid from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'm') and n.nspname not in ('pg_catalog', 'information_schema')
	loop
		execute format('alter table %s set (autovacuum_enabled = false, toast.autovacuum_enabled = false)', relation);
	end loop;
end $$`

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

// liveReads are the bounded whole reads measured on both seeds. The recent-issues read uses its
// caller's planner setting; the other reads scope storetext.LiveReadPageCost to their own statement.
var liveReads = []string{"internal/store Store.LiveClaimsTx 1", "internal/store Store.RecordClaimsTx 1",
	"internal/store Store.ShownClaimsTx 1", "internal/store recordedNames 1", "internal/record Postgres.RecentClaimIssues 1"}

// liveReadCalls is a call of each of liveReads through st, by its inventory line, on the seeds'
// project, alpha. LiveClaimsTx's statement is sent through LiveClaims, the read the minute sweeps
// and the pod update request make, which runs LiveClaimsTx in a read-only transaction of its own.
func liveReadCalls(ctx context.Context, st *Store) map[string]func() error {
	tx := func(body func(ctx context.Context, tx pgx.Tx) error) func() error {
		return func() error { return Transact(ctx, st.pool, body) }
	}
	return map[string]func() error{
		"internal/store Store.LiveClaimsTx 1": func() error { _, err := st.LiveClaims(ctx, "alpha"); return err },
		"internal/store Store.ShownClaimsTx 1": func() error {
			_, err := st.ShownClaims(ctx, "alpha", "ALPHA", time.Now().UTC())
			return err
		},
		"internal/store Store.RecordClaimsTx 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := st.RecordClaimsTx(ctx, tx, "alpha", "ALPHA", time.Now().UTC(), []string{"ALPHA-7", "ALPHA-1"})
			return err
		}),
		"internal/store recordedNames 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, _, _, err := recordedNames(ctx, tx, "alpha", "ALPHA", time.Now().UTC())
			return err
		}),
		"internal/record Postgres.RecentClaimIssues 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			now := time.Now().UTC()
			_, err := record.NewStore().RecentClaimIssues(ctx, tx, "ALPHA", now.Add(-time.Hour), now)
			return err
		}),
	}
}

// requireThroughClaimsLive fails t unless each plan form of statement, the live read key sent on
// the first seed, reads claims through its live index and scans no claim sequentially.
func requireThroughClaimsLive(t *testing.T, key string, statement *pgplan.Statement) {
	t.Helper()
	for _, measured := range statement.Measured {
		index := "claims_live"
		if key == "internal/record Postgres.RecentClaimIssues 1" {
			index = "claims_issue_lifecycle"
		}
		throughLive := slices.ContainsFunc(pgplan.IndexScans(t, measured.Plan, "claims"), func(scan pgplan.Node) bool {
			return scan.Index == index
		})
		if key == "internal/record Postgres.RecentClaimIssues 1" {
			t.Logf("%s, %s plan at the caller's page cost:\n%s", key, measured.Form, pgplan.Outline(t, measured.Plan))
		}
		if sequential := pgplan.SeqScans(t, measured.Plan, "claims"); !throughLive || len(sequential) > 0 {
			t.Errorf("%s, %s plan on the first seed: reads claims through %s %t and scans claims sequentially %d times:\n%s",
				key, measured.Form, index, throughLive, len(sequential), pgplan.Outline(t, measured.Plan))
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
	visibility                                    []measuredClaimPage
}

// liveReadRow is one live read on the second seed in one plan form: as its store function sent it,
// with storetext.LiveReadPageCost, and the same statement with the same values as PostgreSQL plans it alone.
type liveReadRow struct {
	key         string
	read, alone pgplan.Measurement
}

// measuredBlockBound holds the three measured exceptions to their absolute block counts.
func measuredBlockBound(key string, mainTotal int64) (int64, string) {
	switch key {
	case "internal/store recordedNames 1":
		return 18840, "the recorded-names pin of 18840"
	case "internal/record Postgres.RecentClaimIssues 1":
		return 19760, "the recent-issues pin of 19760"
	case "internal/store upsertClaim 1":
		return 47, "the upsert pin of 47"
	default:
		return mainTotal, fmt.Sprintf("main's %d", mainTotal)
	}
}

// spreadBlockBound permits three measured blocks only for these three reads.
func spreadBlockBound(key string, aloneTotal int64) int64 {
	switch key {
	case "internal/store Store.RecordClaimsTx 1", "internal/store Store.ShownClaimsTx 1", "internal/store recordedNames 1":
		return aloneTotal + 3
	default:
		return aloneTotal
	}
}

func exceedsBlockBound(actual, bound int64) bool { return actual > bound }

// measureSpreadSeed measures each read on the spread seed through its function and as the same
// statement in a plain transaction. Three reads allow the measured three-block difference;
// every other read must not exceed the plain statement.
func measureSpreadSeed(t *testing.T) spreadSeed {
	t.Helper()
	ctx := context.Background()
	dsn, seeding, counts, _ := seededBeforeClaimsReads(t, measuredSpreadSeed)
	seed := spreadSeed{counts: counts}
	migrateThrough(t, seeding, shownClaimsVersion)
	seed.visibility = requireVacuumMeasuredClaims(t, seeding)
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
		if key == "internal/record Postgres.RecentClaimIssues 1" {
			requireThroughClaimsLive(t, key, read[0])
			requireThroughClaimsLive(t, key, alone[0])
		}
		for form := range 2 {
			row := liveReadRow{key: key, read: read[0].Measured[form], alone: alone[0].Measured[form]}
			readBlocks, aloneBlocks := pgplan.SharedBlocks(t, row.read.Plan), pgplan.SharedBlocks(t, row.alone.Plan)
			readTotal, aloneTotal := readBlocks.Hit+readBlocks.Read, aloneBlocks.Hit+aloneBlocks.Read
			bound := spreadBlockBound(key, aloneTotal)
			if exceedsBlockBound(readTotal, bound) {
				t.Errorf("%s, %s plan on the second seed: %d shared blocks a call through the function, above the bound %d (the same statement alone read %d)",
					key, row.read.Form, readTotal, bound, aloneTotal)
			}
			seed.rows = append(seed.rows, row)
		}
	}
	requireSameMeasuredClaimPages(t, "spread fixture after measurements", seed.visibility, readMeasuredClaimPages(t, dsn))
	return seed
}

// The problem statements and each statement whose texts this change writes, main's and the new
// one, measured on a test Postgres seeded with ten times production's claims: shared hits, shared
// reads, rows read and heap rows fetched (pgplan's counters) and time a call, each in the plan
// PostgreSQL chooses; and the time the claims_reads migration takes on that seed. No autovacuum
// worker vacuums or analyzes a table of the seed or of a copy of it, so no copy's visibility map
// or statistics move during the run (seededBeforeClaimsReads). main's statements
// run on main's storage and indexes, a copy of the seeded database before the migration, with the
// values the new statement was sent with (the leading ones a shorter text takes). A main statement
// whose text holds a part the walk could not read cannot be sent. PausePodHoldsSince has two
// pinned variants; the run selects its unscoped four-parameter statement and sends that text,
// not a statement rebuilt by the current Go code. A changed pair must send a text absent from
// main's texts, so the run never measures a form main sent as the new statement.
// Three statements use their measured absolute pins; every other new
// statement may not exceed main's blocks. A problem statement must be below main's, and the
// migration must take under 30 seconds and leave claims no fewer pages than main's.
//
// The bounded reads use the live index or the issue-lifecycle index and scan no claims
// sequentially. On a second seed of the same rows, whose live claims lie on every page of claims,
// each reads no more blocks than the same statement without a planner setting, except the three
// reads whose measured allowance is three blocks (spreadBlockBound). RecentClaimIssues retains
// its caller's planner setting.
// The table's second section holds both reads and the second seed's pages.
// The seeds are too large for each CI run: it skips without LEGION_CLAIMS_MEASURE.
func TestClaimsStatementsAtTenTimesProduction(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_CLAIMS_MEASURE") == "" {
		t.Skip("LEGION_CLAIMS_MEASURE is unset: the run seeds 141,000 claims, too large for each CI run; set it to 1 to measure")
	}
	ctx := context.Background()
	before, beforeStore, counts, baseVisibility := seededBeforeClaimsReads(t, measuredSeed)
	mainPages := claimsPages(t, beforeStore)
	beforeStore.Close()

	migrated := pgplan.Copy(t, before)
	migrating, err := Open(ctx, migrated)
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	migrateThrough(t, migrating, shownClaimsVersion)
	took := time.Since(began)
	migratedVisibility := requireVacuumMeasuredClaims(t, migrating)
	requireSameMeasuredClaimPages(t, "seed before and after migration", baseVisibility, migratedVisibility)
	migratedPages := claimsPages(t, migrating)
	migrating.Close()
	growth := migratedPages - mainPages
	t.Logf("the migration took %s on %d claims, %d of them live, and adds %d pages to claims (%d → %d)",
		took.Round(time.Millisecond), counts[0], counts[1], growth, mainPages, migratedPages)
	if took >= 30*time.Second {
		t.Errorf("the migration took %s on the seed, want under 30 s", took)
	}
	if growth < 0 {
		t.Errorf("the migration leaves claims %d pages, fewer than main's %d on the seed", migratedPages, mainPages)
	}

	nowDSN, mainDSN := pgplan.Copy(t, migrated), pgplan.Copy(t, before)
	nowVisibility, mainVisibility := readMeasuredClaimPages(t, nowDSN), readMeasuredClaimPages(t, mainDSN)
	requireSameMeasuredClaimPages(t, "base and head measurement copies", mainVisibility, nowVisibility)
	requireSameMeasuredClaimPages(t, "base seed and base measurement copy", baseVisibility, mainVisibility)
	var nowWriteCopies, mainWriteCopies atomic.Int64
	nowMeter := pgplan.New(t, "claims", writesOnMatchingCopies(migrated, nowVisibility, &nowWriteCopies))
	nowStore := meteredStore(t, nowDSN, nowMeter)
	mainMeter := pgplan.New(t, "claims", writesOnMatchingCopies(before, mainVisibility, &mainWriteCopies))
	mainStore := meteredStore(t, mainDSN, mainMeter)

	records := record.NewStore()
	pods := &PodRecords{store: nowStore, project: "alpha"}
	tx := func(body func(ctx context.Context, tx pgx.Tx) error) func() error {
		return func() error { return Transact(ctx, nowStore.pool, body) }
	}
	var members []string
	for i := 1; i <= 5040; i++ {
		members = append(members, "ALPHA-"+strconv.Itoa(i))
	}
	roots := []string{"ALPHA-1", "ALPHA-201", "ALPHA-401", "ALPHA-601", "ALPHA-801"}
	token := claim.Token(measuredClaimToken)
	sweepAt := time.Now()
	// Each standalone claim read sends the same statement as its transactional form.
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
		"internal/store Store.HasLegacySandboxClaims 1": func() error {
			_, err := nowStore.HasLegacySandboxClaims(ctx, "alpha")
			return err
		},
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
			_, err := records.HolderClaims(ctx, tx, "alpha")
			return err
		}),
		"internal/record Postgres.StepAgentClaims 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.StepAgentClaims(ctx, tx, "ALPHA-7")
			return err
		}),
		"internal/record Postgres.ArchitectLaunches 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ArchitectLaunches(ctx, tx, "alpha", roots)
			return err
		}),
		"internal/record Postgres.ArchitectServed 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := records.ArchitectServed(ctx, tx, "alpha", "ALPHA-1")
			return err
		}),
		"internal/record Postgres.HolderClaimsOfIssue 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.HolderClaimsOfIssue(ctx, tx, "alpha", "ALPHA-7")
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
		"internal/store ClaimTx 1": tx(func(ctx context.Context, tx pgx.Tx) error {
			_, err := ClaimTx(ctx, tx, token)
			return err
		}),
		"internal/store Store.ClaimByBootTokenHash 1": func() error {
			c, found, err := nowStore.ClaimByBootTokenHash(ctx, []byte(measuredBootHash))
			if err == nil && (!found || c.Token != claim.Token(measuredBootToken)) {
				return fmt.Errorf("boot-token lookup found %t, claim %s; want %s", found, c.Token, measuredBootToken)
			}
			return err
		},
		"internal/store Store.ReadClaim 1": func() error {
			c, found, err := nowStore.ReadClaim(ctx, token)
			if err == nil && (!found || c.Token != token) {
				return fmt.Errorf("token lookup found %t, claim %s; want %s", found, c.Token, token)
			}
			return err
		},
		// This is the same readClaims call that readIdleView makes after its first claim read.
		"internal/store readIdleView 2": tx(func(ctx context.Context, tx pgx.Tx) error {
			claims, err := readClaims(ctx, tx, " where c.project = $1 and c.issue = $2", "alpha", "ALPHA-7")
			if err == nil && len(claims) != 5 {
				return fmt.Errorf("idle-view claim read found %d claims, want five", len(claims))
			}
			return err
		}),
		"internal/store Store.ClaimOfProjectTx 1": func() error { _, _, err := nowStore.ClaimOfProject(ctx, "alpha", token); return err },
		"internal/store Store.ShownClaimsPage 1": func() error {
			_, _, err := nowStore.ShownClaimsPage(ctx, "alpha", "ALPHA", sweepAt, "", ClaimsPageLimit)
			return err
		},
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
			_, err := nowStore.PausePodHoldsSince(ctx, "ALPHA", sweepAt.Add(-time.Hour), sweepAt, nil, []string{"ALPHA-7"})
			return err
		},
	}
	maps.Copy(calls, liveReadCalls(ctx, nowStore))
	// mainArgs is the values main's statement takes where they are not the new statement's.
	mainArgs := map[string][]any{
		"internal/record Postgres.ProjectClaims 1": {"alpha"},
	}
	walked, err := claimwalk.Walk("../..", "claims")
	if err != nil {
		t.Fatal(err)
	}
	nowMatcher := walked.Matcher()
	atMain := readStatementTexts(t, "testdata/claims-statements-at-main.txt")
	var rows []measuredRow
	type warmWriteRow struct {
		side string
		form pgplan.Form
		pair pgplan.WritePair
	}
	var warmWrites []warmWriteRow
	// measuredNow is the statement each pair's call sent, as the run measured it, by the pair.
	measuredNow := map[string]*pgplan.Statement{}
	pairs := readMeasuredPairs(t)
	sawUpsert := false
	for index, pair := range pairs {
		if pair.kind == "removed" {
			continue
		}
		if pair.now == "internal/store upsertClaim 1" {
			if index != len(pairs)-1 {
				t.Fatal("the measured claims write must be the last pair")
			}
			requireSameMeasuredClaimPages(t, "base before the measured write", mainVisibility, readMeasuredClaimPages(t, mainDSN))
			requireSameMeasuredClaimPages(t, "head before the measured write", nowVisibility, readMeasuredClaimPages(t, nowDSN))
			sawUpsert = true
		}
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
		for _, statement := range sent {
			if statement.Writes && (pair.now != "internal/store upsertClaim 1" || statement != sent[0]) {
				t.Fatalf("%s changed claims before the final write comparison", pair.now)
			}
		}
		measuredNow[pair.now] = sent[0]
		if pair.kind == "changed" && !slices.ContainsFunc(nowMatcher.Match(sent[0].SQL), func(statement claimwalk.Statement) bool {
			return statement.Key() == pair.now && !slices.Contains(atMain[pair.now], statement.Text)
		}) {
			t.Errorf("%s: the call sent no text of it that main's texts of it lack, so the run would measure a form main sent:\n%s", pair.now, sent[0].SQL)
			continue
		}
		mainTexts := atMain[pair.main]
		if pair.now == "internal/store Store.PausePodHoldsSince 1" {
			text, err := pinnedPauseHoldBaseline(mainTexts)
			if err != nil {
				t.Errorf("select main's %s: %v", pair.main, err)
				continue
			}
			mainTexts = []string{text}
		}
		mainMeter.Reset()
		if len(mainTexts) != 1 {
			t.Errorf("main's %s, the pair of %s, has %d texts, want one", pair.main, pair.now, len(mainTexts))
			continue
		}
		if claimwalk.Unread.MatchString(mainTexts[0]) {
			t.Errorf("main's %s holds %s, a part the walk could not read", pair.main, claimwalk.Unread.FindString(mainTexts[0]))
			continue
		}
		args, explicit := mainArgs[pair.now]
		if !explicit {
			args = sent[0].Args[:min(parameters(mainTexts[0]), len(sent[0].Args))]
		}
		if pair.now == "internal/record Postgres.RecentClaimIssues 1" {
			args = []any{sent[0].Args[1], sent[0].Args[3], sent[0].Args[4], sent[0].Args[5]}
		}
		options := pgx.TxOptions{}
		if pair.now == "internal/store Store.PausePodHoldsSince 1" {
			options.AccessMode = pgx.ReadOnly
		}
		if err := TransactWith(ctx, mainStore.pool, options, func(ctx context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, mainTexts[0], args...)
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
		if mainSent[0].Writes != sent[0].Writes {
			t.Fatalf("%s writes claims on only one side of the comparison", pair.now)
		}
		for form := range 2 {
			rows = append(rows, measuredRow{pair: pair, main: mainSent[0].Measured[form], now: sent[0].Measured[form]})
		}
		if pair.now == "internal/store upsertClaim 1" {
			for _, form := range []pgplan.Form{pgplan.Generic, pgplan.Custom} {
				for _, target := range []struct {
					side      string
					meter     *pgplan.Meter
					statement *pgplan.Statement
				}{{"main", mainMeter, mainSent[0]}, {"new", nowMeter, sent[0]}} {
					warm, err := target.meter.MeasureWriteTwice(ctx, target.statement, form)
					if err != nil {
						t.Errorf("%s %s upsert pair: %v", target.side, form, err)
						continue
					}
					if warm.First.RowsRead != 1 || warm.Second.RowsRead != 1 {
						t.Errorf("%s %s upsert pair read %d and %d claim rows, want one each", target.side, form, warm.First.RowsRead, warm.Second.RowsRead)
					}
					warmWrites = append(warmWrites, warmWriteRow{target.side, form, warm})
				}
			}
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
	mainAfter, nowAfter := readMeasuredClaimPages(t, mainDSN), readMeasuredClaimPages(t, nowDSN)
	if !sawUpsert {
		t.Fatal("the final claims write was not measured")
	}

	var table strings.Builder
	commit := os.Getenv("LEGION_CLAIMS_MEASURE_COMMIT")
	fmt.Fprintf(&table, "Measured at commit %s, %s, on PostgreSQL with %d claims, %d of them live; the migration took %s; the migration adds %d pages to claims (%d → %d).\n\n",
		commit, time.Now().UTC().Format(time.RFC3339), counts[0], counts[1], took.Round(time.Millisecond), growth, mainPages, migratedPages)
	fmt.Fprintf(&table, "Occupied claim blocks and visibility (inclusive ranges):\n- base seed: %s\n- migrated seed: %s\n- base and head at every comparison: %s\n- base after the final write: %s\n- head after the final write: %s\n\n",
		describeMeasuredClaimPages(baseVisibility), describeMeasuredClaimPages(migratedVisibility),
		describeMeasuredClaimPages(mainVisibility), describeMeasuredClaimPages(mainAfter), describeMeasuredClaimPages(nowAfter))
	fmt.Fprintf(&table, "Write measurement copies checked against those states: base %d, head %d.\n\n",
		mainWriteCopies.Load(), nowWriteCopies.Load())
	table.WriteString("| Pair | Statement now (main's) | Plan | Hits main → new | Reads main → new | Rows read main → new | Heap rows main → new | Workers main → new | ms main → new |\n")
	table.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	for _, row := range rows {
		mainBlocks, nowBlocks := pgplan.SharedBlocks(t, row.main.Plan), pgplan.SharedBlocks(t, row.now.Plan)
		main := row.pair.main
		if main == row.pair.now {
			main = "same"
		}
		plan := row.now.Form.String()
		fmt.Fprintf(&table, "| %s | %s (%s) | %s | %d → %d | %d → %d | %d → %d | %d → %d | %d → %d | %.3f → %.3f |\n",
			row.pair.kind, strings.TrimPrefix(row.pair.now, "internal/"), strings.TrimPrefix(main, "internal/"), plan,
			mainBlocks.Hit, nowBlocks.Hit, mainBlocks.Read, nowBlocks.Read, row.main.RowsRead, row.now.RowsRead,
			row.main.HeapRowsFetched, row.now.HeapRowsFetched, row.main.Workers, row.now.Workers,
			row.main.ExecutionTime, row.now.ExecutionTime)
		mainTotal, nowTotal := mainBlocks.Hit+mainBlocks.Read, nowBlocks.Hit+nowBlocks.Read
		bound, named := measuredBlockBound(row.pair.now, mainTotal)
		if exceedsBlockBound(nowTotal, bound) {
			t.Errorf("%s, %s plan: %d shared blocks a call, above %s", row.pair.now, plan, nowTotal, named)
			if row.pair.now == "internal/store upsertClaim 1" {
				t.Log("upsert plan: each node's shared buffers include its children")
				for i, node := range pgplan.Nodes(t, row.now.Plan) {
					t.Logf("node %d parent=%d %s: loops=%.0f rows/loop=%.2f shared hits=%.0f reads=%.0f",
						i, node.Parent, node.String(), node.Loops, node.Rows, node.SharedHitBlocks, node.SharedReadBlocks)
				}
			}
		}
		if row.pair.kind == "problem" && nowTotal >= mainTotal {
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

	if len(warmWrites) != 4 {
		t.Errorf("measured %d baseline/head generic/custom upsert pairs, want four", len(warmWrites))
	}
	if mainWriteCopies.Load() == 0 || nowWriteCopies.Load() == 0 {
		t.Errorf("no write measurement copies checked: base %d, head %d", mainWriteCopies.Load(), nowWriteCopies.Load())
	}
	table.WriteString("\nThe captured upsert on main and new, replayed and measured exactly as the pin with pgplan (fresh database and backend per pair). The first reading is cold for that backend, not necessarily for the OS cache; the second uses the same backend after rollback:\n\n")
	table.WriteString("| Side | Plan | Backend PID | First hits + reads | Second hits + reads | First ms | Second ms |\n")
	table.WriteString("| --- | --- | ---: | ---: | ---: | ---: | ---: |\n")
	for _, row := range warmWrites {
		first, second := pgplan.SharedBlocks(t, row.pair.First.Plan), pgplan.SharedBlocks(t, row.pair.Second.Plan)
		fmt.Fprintf(&table, "| %s | %s | %d | %d | %d | %.3f | %.3f |\n", row.side, row.form, row.pair.BackendPID,
			first.Hit+first.Read, second.Hit+second.Read, row.pair.First.ExecutionTime, row.pair.Second.ExecutionTime)
	}

	spread := measureSpreadSeed(t)
	fmt.Fprintf(&table, "\nThe second seed holds %d claims, %d of them live, inserted so that four or five retired claims stand between two live ones: "+
		"the table claims holds %d heap pages, %d of them holding a claim and %d a live claim, and claims_live %d pages. "+
		"Each read sent through its store function (random_page_cost %s for the scoped live reads), "+
		"beside the same statement with the same values sent with no planner setting changed:\n\n",
		spread.counts[0], spread.counts[1], spread.tablePages, spread.claimPages, spread.livePages, spread.indexPages, storetext.LiveReadPageCost)
	fmt.Fprintf(&table, "Spread measurement visibility before and after: %s\n\n", describeMeasuredClaimPages(spread.visibility))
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
