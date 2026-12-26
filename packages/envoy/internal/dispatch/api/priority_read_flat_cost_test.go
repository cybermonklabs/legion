//go:build !race

package api

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore/prioritytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// requireHeavyPrioritiesFixture skips a test whose fixture, what, is a build Job's work: it
// runs where DISPATCH_PRIORITIES_HEAVY=1, which that Job sets.
func requireHeavyPrioritiesFixture(t *testing.T, what string) {
	t.Helper()
	if os.Getenv("DISPATCH_PRIORITIES_HEAVY") != "1" {
		t.Skipf("DISPATCH_PRIORITIES_HEAVY=1 is required for %s, which a build Job runs", what)
	}
}

// openPrioritiesFixtureCopy opens a database of the test's own made from the disposable copy
// DISPATCH_PRIORITIES_FIXTURE_URL names, nil where it names none, and drops it when the test ends.
// The named copy stays as it was: the tests here that run beside each other each write their own,
// and the test of two builds makes its databases from the same copy (cmd/dispatch's
// priorityAnswerDatabases). Postgres copies a database only while nothing is connected to it, so
// the copy is made over a connection to the server's own postgres database (testdb.DatabaseOn),
// and nothing here connects to the named one. It moves close times away from the seven-day edge so
// a close cannot age out between reads, migrates the database with this tree's runner and runs the
// fills of priority_members (fillPriorityMembers), so a server over it reads the stored
// membership and its fields, as a deployment of this tree does once its boot has filled them. A
// failure names the variable and never its URL, which carries a credential.
func openPrioritiesFixtureCopy(t *testing.T) *store.Store {
	t.Helper()
	fixtureURL := os.Getenv("DISPATCH_PRIORITIES_FIXTURE_URL")
	if fixtureURL == "" {
		return nil
	}
	server, err := url.Parse(fixtureURL)
	if err != nil {
		t.Fatal("DISPATCH_PRIORITIES_FIXTURE_URL does not parse as a URL")
	}
	template := strings.TrimPrefix(server.Path, "/")
	if template == "" {
		t.Fatal("DISPATCH_PRIORITIES_FIXTURE_URL names no database")
	}
	copyURL := testdb.DatabaseOn(t, testdb.DatabaseURL(*server, "postgres"), template, "priorities_fixture_copy")
	database, err := store.Open(t.Context(), copyURL)
	if err != nil {
		t.Fatalf("open a copy of the disposable priorities fixture: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate a copy of the disposable priorities fixture: %v", err)
	}
	prioritytest.HoldClosesFromTheWeekEdge(t, database.Pool, "the copy")
	fillPriorityMembers(t, database)
	return database
}

// TestThePrioritiesReadCostDoesNotGrowWithTheIssues measures the shared buffers of the four route
// forms on a fixture and on the same fixture with nine extra issues per original issue, none of
// which advances a priority, over the stored membership with every fill done. The control is the
// read of walkBaseCommit, before the projection (priority_read_flat_cost_base_test.go), sent
// through the same harness on the same fixture: it walks, so it must still pay for the extra
// issues.
func TestThePrioritiesReadCostDoesNotGrowWithTheIssues(t *testing.T) {
	t.Parallel()
	requireHeavyPrioritiesFixture(t, "a fixture grown to ten times its issues")
	fixture := "corpus"
	var small, large *store.Store
	if database := openPrioritiesFixtureCopy(t); database != nil {
		fixture = "copy"
		small = withJITOff(t, database)
		large = small
	} else {
		corpus := seedPrioritiesReadCorpus(t)
		t.Log(corpus.census)
		corpus.census.hold(t)
		small, large = corpus.database, seedPrioritiesReadCorpus(t).database
	}
	t.Logf("the control is readPriorities at %s, frozen in priority_read_flat_cost_base_test.go", walkBaseCommit)

	smallIssues, smallPairs := flatCostCensus(t, small)
	if smallIssues == 0 || len(smallPairs) == 0 {
		t.Fatalf("%s holds %d issues and %d member pairs; the test needs both", fixture, smallIssues, len(smallPairs))
	}
	vacuumFlatCostFixture(t, small)
	before := readFlatCostState(t, small)
	growFlatCostFixture(t, large, 9*smallIssues)
	for _, form := range readFlatCostState(t, large) {
		t.Logf("c-flat-cost: before-vacuum: fixture=%s form=%s head=%.1f base=%.1f",
			fixture, form.name, form.head.total, form.base.total)
		logFlatCostHeapFetches(t, fixture, form, "before-vacuum")
	}
	vacuumFlatCostFixture(t, large)
	largeIssues, largePairs := flatCostCensus(t, large)
	t.Logf("c-flat-cost: census: fixture=%s small_issues=%d large_issues=%d small_pairs=%d large_pairs=%d", fixture, smallIssues, largeIssues, len(smallPairs), len(largePairs))
	if largeIssues < 10*smallIssues {
		t.Errorf("large fixture has %d issues, want at least %d", largeIssues, 10*smallIssues)
	}
	if !slices.Equal(smallPairs, largePairs) {
		t.Error("the large fixture does not hold exactly the small fixture's member pairs")
	}
	after := readFlatCostState(t, large)
	for i, form := range before {
		grown := after[i]
		logFlatCostHeapFetches(t, fixture, grown, "after-vacuum")
		ratio, baseRatio := grown.head.total/form.head.total, grown.base.total/form.base.total
		t.Logf("c-flat-cost: reading: fixture=%s form=%s small=%.1f large=%.1f ratio=%.4f base_small=%.1f base_large=%.1f base_ratio=%.4f",
			fixture, form.name, form.head.total, grown.head.total, ratio, form.base.total, grown.base.total, baseRatio)
		logFlatCostParts(t, fixture, form.name, "head", form.head.parts, grown.head.parts)
		logFlatCostParts(t, fixture, form.name, "base", form.base.parts, grown.base.parts)
		if !bytes.Equal(form.answer, grown.answer) {
			t.Errorf("%s answer bytes changed after adding nonmember issues: %s", form.name, firstJSONDifference(form.answer, grown.answer))
		}
		if ratio > 1.10 {
			t.Errorf("%s shared buffers grew by %.2f%%, want at most 10%%", form.name, 100*(ratio-1))
		}
		if baseRatio <= 1.10 {
			t.Errorf("%s fixture does not grow a walk: frozen read shared buffers grew by %.2f%%, want more than 10%%", form.name, 100*(baseRatio-1))
		}
	}
}

// flatCostPair identifies a member without relying on fields copied into the projection.
type flatCostPair struct{ issue, priority string }

// flatCostCensus takes the issue count and the sorted member pairs from the independent Go walk.
func flatCostCensus(t *testing.T, database *store.Store) (int, []flatCostPair) {
	t.Helper()
	raw := prioritytest.ReadRawRows(t, database.Pool)
	members := prioritytest.ExpectedMembers(raw)
	pairs := make([]flatCostPair, len(members))
	for i, member := range members {
		pairs[i] = flatCostPair{member.IssueKey, member.PriorityID}
	}
	slices.SortFunc(pairs, func(a, b flatCostPair) int {
		return cmp.Or(cmp.Compare(a.issue, b.issue), cmp.Compare(a.priority, b.priority))
	})
	return len(raw.Issues), pairs
}

// growFlatCostFixture adds groups of four nonmembers under one existing public project. Each
// group's first issue has no parent and the other three hang from it; no new issue can inherit
// a fixture priority. The only event of each issue is the creation named by its cached pair.
func growFlatCostFixture(t *testing.T, database *store.Store, extra int) {
	t.Helper()
	ctx := t.Context()
	result, err := database.Pool.Exec(ctx, `
		with project as (
			select key, greatest(next_number, coalesce((
				select max(i.number) + 1 from issues i where i.project_key = p.key
			), 1)) as first_number
			from projects p where visibility = 'public' order by key collate "C" limit 1
		), reserve as (
			update projects p set next_number = project.first_number + $1::int
			from project where p.key = project.key returning p.key, project.first_number
		), extra as (
			select p.key as project, p.first_number + n as number,
				case when n % 4 <> 0 then p.key || '-' || (p.first_number + n - n % 4) end as parent,
				(array['todo', 'triage', 'backlog', 'icebox', 'done'])[n % 5 + 1] as status,
				now() - interval '9 days' as created_at
			from reserve p cross join generate_series(0, $1 - 1) n
		), added as (
			insert into issues (key, project_key, number, title, status, parent_key, created_by,
				created_at, updated_at, closed_at, rank, last_seq, last_event_at, last_event_at_seq)
			select project || '-' || number, project, number, 'Unrelated work item ' || number,
				status, parent, $2::jsonb, created_at, created_at,
				case when status = 'done' then created_at end,
				lpad(number::text, 8, '0') || '/' || md5(project || '-' || number), 1, created_at, 1
			from extra order by number
			returning key, project_key, number, title, status, parent_key, rank, created_at
		)
		insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
		select key, 1, 'issue.created', $2::jsonb, jsonb_build_object(
			'key', key, 'project', project_key, 'number', number, 'title', title, 'status', status,
			'parent', parent_key, 'rank', rank, 'last_seq', 1
		), false, created_at, created_at
		from added
	`, extra, seededWriter)
	if err != nil {
		t.Fatalf("add the unrelated issues and their creation events: %v", err)
	}
	if result.RowsAffected() != int64(extra) {
		t.Fatalf("added %d unrelated creation events, want %d", result.RowsAffected(), extra)
	}
}

// vacuumFlatCostFixture vacuums and analyzes the tables the two reads scan before a state is
// measured. An insert clears the visibility-map bit of each heap page it writes, so until a vacuum
// marks the page again, an index-only scan reads the heap page of every row it returns, as the
// scan of issues_in_flight does of the open issues in flight after growFlatCostFixture's inserts.
// That count follows the writes since the last vacuum, which autovacuum's insert threshold bounds
// in a deployment, and not the count of issues, so both states are measured after a vacuum and the
// ratio compares the reads' cost alone. The heap fetches of each index-only scan are printed
// before and after the vacuum (logFlatCostHeapFetches).
func vacuumFlatCostFixture(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `vacuum (analyze) issues, events, asks, priority_tuples, priority_nodes, priority_members`); err != nil {
		t.Fatalf("vacuum the tables the priorities read: %v", err)
	}
}

// flatCostForm is one state's answer and buffer measurements of both reads for one wire form:
// head, the route over the stored membership, and base, walkBaseCommit's read.
type flatCostForm struct {
	name       string
	answer     []byte
	head, base flatCostReading
}

// readFlatCostState reads the real routes and the frozen read on the same one-connection server.
// Both use the generic plan, so they face the same planning rules in each state. The route must
// send the statement over the stored membership and its fields (priorityReadQuery,
// prioritySummaryQuery), which it sends once every fill has recorded itself done: a reading of
// any other is no reading of the read this test holds. The frozen read takes no wire version,
// only whether a form is a summary, so it is measured once for each of the two, and that reading
// serves both versions' forms.
func readFlatCostState(t *testing.T, database *store.Store) []flatCostForm {
	t.Helper()
	served := newPrioritiesReadServer(t, database, prioritiesReadPlans[0])
	ctx := context.WithValue(t.Context(), countedRead{}, true)
	out := make([]flatCostForm, len(prioritytest.RouteForms))
	bases := make(map[bool]flatCostReading, 2)
	for i, form := range prioritytest.RouteForms {
		warm, request := served.warm(t, form.Target)
		statements := request.own
		stored := fieldsFillText(form.Summary, true)
		if !slices.ContainsFunc(statements, func(s prioritiesReadStatement) bool { return s.sql == stored }) {
			t.Fatalf("%s sends no statement over the stored membership and its fields, so it does not read what every fill wrote", form.Name)
		}
		answer := warm.Body.Bytes()
		head := measureFlatCostReads(t, served, func() []prioritiesReadStatement {
			response, sent, _ := served.counted(t, form.Target)
			if !bytes.Equal(answer, response.Body.Bytes()) {
				t.Fatalf("%s answer changed between warm and measured reads: %s", form.Name, firstJSONDifference(answer, response.Body.Bytes()))
			}
			return prioritiesReadStatements(sent)
		})
		base, measured := bases[form.Summary]
		if !measured {
			readBase := func() []prioritiesReadStatement {
				served.trace.take()
				if err := walkBaseReadPriorities(ctx, served.store.Pool, form.Summary); err != nil {
					t.Fatalf("frozen %s read: %v", form.Name, err)
				}
				sent, _ := served.trace.take()
				if len(sent) == 0 {
					t.Fatalf("the trace saw no statement for the frozen %s read", form.Name)
				}
				statements := prioritiesReadStatements(sent)
				for i, statement := range statements {
					switch statement.sql {
					case walkBaseReadQuery:
						statements[i].name = "the full statement"
					case walkBaseSummaryQuery:
						statements[i].name = "the summary statement"
					}
				}
				return statements
			}
			for range prioritiesReadWarmReads {
				readBase()
			}
			base = measureFlatCostReads(t, served, readBase)
			bases[form.Summary] = base
		}
		out[i] = flatCostForm{name: form.Name, answer: answer, head: head, base: base}
	}
	return out
}

// flatCostReading holds the median of each whole request and the medians of its parts. The
// parts overlap: only statement totals, not the parts, contribute to the request total.
// The first measured request records each index-only scan in the warmed generic plans.
type flatCostReading struct {
	total float64
	parts map[string]float64
	scans []prioritiesIndexOnlyScan
}

// measureFlatCostReads explains every captured statement with its actual arguments. The unit
// of the median is a request, not a statement or a node in a plan.
func measureFlatCostReads(t *testing.T, served prioritiesReadServer, read func() []prioritiesReadStatement) flatCostReading {
	t.Helper()
	const runs = 20
	var totals [runs]float64
	var scans []prioritiesIndexOnlyScan
	parts := make(map[string][]float64)
	for run := range totals {
		for i, statement := range read() {
			plan := served.explain(t, statement)
			if run == 0 {
				scans = append(scans, plan.indexOnlyScans...)
			}
			name := fmt.Sprintf("%d %s", i+1, statement.name)
			add := func(part string, buffers float64) {
				if parts[part] == nil {
					parts[part] = make([]float64, runs)
				}
				parts[part][run] += buffers
			}
			totals[run] += plan.buffers()
			add(name, plan.buffers())
			for j, part := range plan.parts {
				add(fmt.Sprintf("%s / %d %s", name, j+1, part.name), part.buffers)
			}
		}
	}
	medians := make(map[string]float64, len(parts))
	for part, buffers := range parts {
		medians[part] = flatCostMedian(buffers)
	}
	return flatCostReading{total: flatCostMedian(totals[:]), parts: medians, scans: scans}
}

// flatCostMedian sorts the even-sized sample and averages the two middle counts.
func flatCostMedian(buffers []float64) float64 {
	slices.Sort(buffers)
	mid := len(buffers) / 2
	return (buffers[mid-1] + buffers[mid]) / 2
}

// logFlatCostHeapFetches prints each index-only scan separately, even when two use the same index.
func logFlatCostHeapFetches(t *testing.T, fixture string, form flatCostForm, state string) {
	t.Helper()
	for _, scan := range form.head.scans {
		t.Logf("c-flat-cost: heap-fetches: fixture=%s form=%s state=%s part=%q index=%s heap_fetches=%d",
			fixture, form.name, state, scan.part, scan.index, scan.heapFetches)
	}
}

// logFlatCostParts prints every statement and subplan, including one absent from either state.
func logFlatCostParts(t *testing.T, fixture, form, build string, small, large map[string]float64) {
	t.Helper()
	parts := maps.Clone(small)
	maps.Copy(parts, large)
	for _, part := range slices.Sorted(maps.Keys(parts)) {
		t.Logf("c-flat-cost: part: fixture=%s form=%s build=%s part=%q small=%.1f large=%.1f", fixture, form, build, part, small[part], large[part])
	}
}
