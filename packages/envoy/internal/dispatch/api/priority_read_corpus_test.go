//go:build !race

package api

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// How the corpus of production's counts the priorities read is measured and compared over is
// built, and what it is held to: the corpus of
// TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan,
// TestThePrioritiesReadKeepsItsPlansWithAProjectNamed,
// TestThePrioritiesReadAnswersAsTheMergeBaseAnswers,
// TestThePrioritiesReadWalksIssuesOnceOnTheCorpus,
// TestThePrioritiesReadCostDoesNotGrowWithTheIssues and
// TestThePrioritiesReadAnswersAsTheMergeBaseAnswersAfterEachWrite, the same corpus at ten times
// its members of TestThePrioritiesReadAtTenTimesTheMembers, and the seed
// TestBuildThePrioritiesReadCorpusInto builds for scripts/e2e/dispatch-priorities-both-forms.sh. It
// is a file of its own for the reason priority_speed_seed_test.go is: none of it is a reading.
//
// The projects and their first issues are written here, by COPY (priority_fixture_test.go); every
// other row by testdata/priorities-read-corpus.sql, which takes production's shape as production
// answered it, and whose header says what it holds, what it could not reach and why. Nothing is
// drawn at random, so every run builds the same database. The seed is some 780,000 events and
// an issues table of production's width, heavy work for a pod, so these tests carry
// `//go:build !race` and run in build Jobs and in api_pg_stat_test, on the Postgres of its own that
// preloads pg_stat_statements (//bazel/postgres:server_pg_stat). The triggers of priority_members
// keep it through the file's writes, and the fills of priority_members run after them
// (fillPriorityMembers), so the read reads the stored membership, its fields and its chains over
// the corpus as it does over a filled deployment.

//go:embed testdata/priorities-read-corpus.sql
var prioritiesReadCorpusSQL string

// The corpus's projects: the 23 that hold issues, the largest first, as production's 23 are, and
// the 2 that hold none, as production's 2 do. testdata/priorities-read-corpus.sql names how many
// issues each of the 23 holds, in this order.
var readCorpusProjects = []string{
	"PRDA", "PRDB", "PRDC", "PRDD", "PRDE", "PRDF", "PRDG", "PRDH", "PRDI", "PRDJ", "PRDK", "PRDL",
	"PRDM", "PRDN", "PRDO", "PRDP", "PRDQ", "PRDR", "PRDS", "PRDT", "PRDU", "PRDV", "PRDW",
}

var readCorpusEmptyProjects = []string{"PRDX", "PRDY"}

// The counts, as production answered them where its plans show them, and scaled to those where
// they do not (testdata/priorities-read-corpus.sql says which), which the corpus prints in its
// first line and is held to before anything is read over it (readCorpusCensus.hold).
const (
	readCorpusIssues         = 17646
	readCorpusLivePriorities = 14
	readCorpusGonePriorities = 6
	readCorpusAdvancing      = 11225
	readCorpusStating        = 899
	// readCorpusRelations is how many asserted `advances` relations the live priorities hold:
	// one on each issue that states one.
	readCorpusRelations = 899
	// readCorpusDepth is how far below the issue that states its relation the deepest member
	// stands: ten levels, which the walk takes eleven steps to read.
	readCorpusDepth = 10
	// What the walk from those 899 relations makes: 13,657 rows, 899, 4,943, 4,557, 2,380, 586,
	// 159, 53, 30, 30, 18 and 2 of them by depth, which are 12,273 (issue, priority) pairs.
	readCorpusWalkRows = 13657
	readCorpusPairs    = 12273
	// Production's priorities are uneven, the largest 2,977 members; the corpus holds fourteen
	// counts from 2,977 down to 4, and the census reads the largest and the smallest of them.
	readCorpusLargestPriority  = 2977
	readCorpusSmallestPriority = 4
	readCorpusParked           = 991
	// readCorpusBacklogSeeds is how many of the relations' own issues stand open in backlog or
	// icebox: the rows the second fault's climb starts from (priorityBacklogTerms' backlog_keys).
	readCorpusBacklogSeeds = 255
	// The spread of events per issue: production's median, and the mean and the most of what the
	// corpus writes, which is production's spread cut to what the build has time for (its p90 is
	// 194, its p99 1,356 and its most 17,360, against 120, 300 and 499 here).
	readCorpusEventsMedian = 15
	readCorpusEventsMean   = 44
	readCorpusEventsMost   = 500
	// What the issues cost to read, which is what the planner sizes every plan over them from.
	// Production holds 3,512 heap pages for its 17,646 rows, and at an earlier read 13,379 TOAST
	// pages and rows of 7,133 bytes (pg_column_size); testdata/priorities-read-corpus.sql says
	// what the corpus holds. Each is held as a floor: which page a row lands on is the server's to
	// decide, and a corpus narrower than this is one whose plans are not production's.
	readCorpusHeapPagesLeast  = 3200
	readCorpusToastPagesLeast = 11000
	readCorpusRowBytesLeast   = 5000
)

// What the full read and the summary with no project answer over the corpus. The open pairs of
// an issue and a priority by status, the claimed ones, the open asks on them and the pairs closed
// in the last seven days; 214 open issues in flight advance no priority, which is the first fault.
// Of the 255 relations' own issues that stand open in backlog or icebox, the second fault holds
// the 225 that state a priority no issue above them carries (priorityBacklogTerms): 181 of the
// seeds that have no parent, and 44 seeds that hang under a tree of another priority, which no
// issue above them states; the other 30 restate the priority of the tree they hang under. Each of
// the 225 states one priority of its own, so the fault's counts by priority add to 225 too.
var readCorpusOpenPairs = map[string]int{
	"in_progress": 1388, "todo": 952, "backlog": 811, "triage": 297, "icebox": 282, "needs_review": 278, "testing": 152, "retro": 57,
}

const (
	readCorpusClaimed        = 590
	readCorpusOpenAsks       = 77
	readCorpusClosedRecently = 2040
	readCorpusUnplaced       = 214
	readCorpusBacklog        = 225
	readCorpusBacklogPairs   = 225
)

// readCorpus is the corpus as the four tests address it: its database, whose every connection
// runs with JIT off (withJITOff), and the counts its first line reports.
type readCorpus struct {
	database *store.Store
	census   readCorpusCensus
}

// readCorpusTemplate is the key of the template the corpus is built in (storetest.OpenFrom).
const readCorpusTemplate = "the priorities read's corpus of production's counts (buildPrioritiesReadCorpus)"

// readCorpusBuilt is the template's census, read once when buildPrioritiesReadCorpus builds it.
// Every clone holds the template's rows, so it is every clone's census until a test writes its
// own; storetest.OpenFrom builds the template inside a sync.Once, which every caller passes
// before it reads this.
var readCorpusBuilt readCorpusCensus

// seedPrioritiesReadCorpus is a database of its own holding the corpus, a clone of a template
// built once per test binary (buildPrioritiesReadCorpus), whose every connection runs with JIT
// off (withJITOff), and its counts. The caller prints them as its first line and holds them
// (readCorpusCensus.hold). A clone copies the template's files, so it holds the statistics and
// the visibility map the template's vacuum (analyze) wrote, and its planner reads the corpus as
// the template's would; what a test writes stays in its clone.
func seedPrioritiesReadCorpus(t *testing.T) readCorpus {
	t.Helper()
	database := storetest.OpenFrom(t, readCorpusTemplate, func(databaseURL string) error {
		return buildPrioritiesReadCorpus(t, databaseURL)
	})
	return readCorpus{database: withJITOff(t, database), census: readCorpusBuilt}
}

// buildPrioritiesReadCorpus writes the corpus at multiple 1 into the template databaseURL names
// (writePrioritiesReadCorpus) and reads its counts into readCorpusBuilt, for every test that takes
// a clone of it.
func buildPrioritiesReadCorpus(t *testing.T, databaseURL string) error {
	t.Helper()
	began := time.Now()
	return writePrioritiesReadCorpus(t, databaseURL, 1, func(database *store.Store, owed int) {
		readCorpusBuilt = readCorpusCensusOf(t, database)
		readCorpusBuilt.filled = owed
		readCorpusBuilt.took = time.Since(began)
	})
}

// writePrioritiesReadCorpus migrates the database databaseURL names with this tree's runner,
// writes the corpus at multiple (the file's priorities_read_corpus.multiple), fills the
// newest-event pair of the issues it wrote by COPY by running 20261125144002's file as the runner
// applies it (fillNewestEventPairs), runs the four fills of priority_members, of the membership,
// of the fields it stores, of its order and of its chains (fillPriorityMembers), so the corpus stands as a
// deployment does once this release has migrated it and its boot has filled it, and settles it
// (settleSpeedCorpus). inspect reads the settled database, with the newest-event pairs owed before
// their fill (newestEventPairsOwed), before its pool closes; the pool closes before it returns, as
// storetest.OpenFrom requires of a template.
func writePrioritiesReadCorpus(t *testing.T, databaseURL string, multiple int, inspect func(*store.Store, int)) error {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the corpus's template: %w", err)
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate the corpus's template: %w", err)
	}
	// As a boot does after its migrations on a table this small (store.BuildSearchIndexes).
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		return fmt.Errorf("build the search indexes on the corpus's template: %w", err)
	}
	at := time.Now().UTC().Add(-62 * 24 * time.Hour).Truncate(time.Second)
	projectRows := make([][]any, 0, len(readCorpusProjects)+len(readCorpusEmptyProjects))
	issueRows := make([][]any, 0, len(readCorpusProjects))
	eventRows := make([][]any, 0, len(readCorpusProjects))
	for _, project := range readCorpusProjects {
		first := seededIssueKey(project, 1)
		projectRows = append(projectRows, seededProject(project, 1, at))
		issueRows = append(issueRows, seededIssueRow{
			key: first, project: project, number: 1, title: "The first issue of " + project,
			status: model.IssueStatusTriage, rank: seededRank(1), at: at, lastSeq: 1,
		}.values())
		eventRows = append(eventRows, seededEvent(first, 1, "issue.created", seededIssuePayload(t, model.IssueStatusTriage), at))
	}
	// The two projects that hold no issue, which production holds too: nothing is written under
	// them, so each continues its numbering from 1.
	for _, project := range readCorpusEmptyProjects {
		projectRows = append(projectRows, seededProject(project, 0, at))
	}
	copySeededRows(t, database, "projects", seededProjectColumns, projectRows)
	copySeededRows(t, database, "issues", seededIssueColumns, issueRows)
	copySeededRows(t, database, "events", seededEventColumns, eventRows)

	// The file reads the projects that hold issues from one setting and keeps its working tables
	// as temporary ones, both of which belong to one session, so it runs on one connection after
	// them.
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("take the connection the corpus is written on: %w", err)
	}
	if _, err := connection.Exec(ctx,
		`select set_config('priorities_read_corpus.projects', $1, false)`,
		strings.Join(readCorpusProjects, ",")); err != nil {
		connection.Release()
		return fmt.Errorf("name the corpus's projects: %w", err)
	}
	if multiple != 1 {
		if _, err := connection.Exec(ctx, `select set_config('priorities_read_corpus.multiple', $1, false)`, fmt.Sprint(multiple)); err != nil {
			connection.Release()
			return fmt.Errorf("set the corpus multiple: %w", err)
		}
	}
	if _, err := connection.Exec(ctx, prioritiesReadCorpusSQL); err != nil {
		connection.Release()
		return fmt.Errorf("write the corpus (testdata/priorities-read-corpus.sql): %w", err)
	}
	connection.Release()
	owed := newestEventPairsOwed(t, database)
	fillNewestEventPairs(t, database)
	fillPriorityMembers(t, database)
	settleSpeedCorpus(t, database)
	inspect(database, owed)
	return nil
}

// newestEventPairsOwed is how many rows 20261125144002's fill is to write when it runs next: the
// rows its own `unfilled` term takes, those whose last_seq names an event their pair does not.
// The file writes the pair of every issue it writes, so these are the issues the caller wrote by
// COPY, and the census reports the count so a corpus that left the fill nothing to do says so.
func newestEventPairsOwed(t *testing.T, database *store.Store) int {
	t.Helper()
	var owed int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from issues where last_seq > 0 and last_event_at_seq is distinct from last_seq`).Scan(&owed); err != nil {
		t.Fatalf("count the rows the fill is to write: %v", err)
	}
	return owed
}

// withJITOff is a store on database's database whose every connection runs with JIT off, as
// production's Cloud SQL runs: under the default jit = on a reading times compilation production
// never pays (benchtime.Open). Every pool the readings open is opened from this one's
// configuration (storetest.Reopened, storetest.Traced), so every connection they read on runs
// with it too, which requireReadCorpusJITOff reads back before anything is read.
func withJITOff(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["jit"] = "off"
	})
}

// requireReadCorpusJITOff prints `jit = <value>` as show jit reads it on a connection of
// database, and stops the test unless it is off.
func requireReadCorpusJITOff(t *testing.T, database *store.Store, what string) {
	t.Helper()
	var jit string
	if err := database.Pool.QueryRow(context.Background(), "show jit").Scan(&jit); err != nil {
		t.Fatalf("show jit on the connections of %s: %v", what, err)
	}
	t.Logf("jit = %s on the connections of %s (show jit)", jit, what)
	if jit != "off" {
		t.Fatalf("jit = %s on the connections of %s, want off as production's Cloud SQL runs: a reading under JIT times compilation production never pays", jit, what)
	}
}

// readCorpusCensus is what the corpus holds, read from its tables rather than from how it was
// built: the counts R1 names, the walk the read takes over it, the width of the issues the
// planner sizes every plan from, the collation its keys are compared under, the spread of events
// per issue, how many rows 20261125144002's fill wrote, the issues whose events do not rise in
// created_at with seq or whose last_seq is not their newest seq, the stored membership beside the
// walk, the rows whose stored fields are not their issue's, the record of three of the fills of
// priority_members (the membership's, the fields' and the chains'), and the database's size.
type readCorpusCensus struct {
	issues, livePriorities, gonePriorities, advancing, stating, relations, deepest, parked int
	walkRows, pairs, largestPriority, smallestPriority                                     int
	unplaced, backlogSeeds                                                                 int
	events, eventsMedian, eventsMost                                                       int
	eventsMean                                                                             float64
	heapPages, toastPages                                                                  int
	rowBytes                                                                               float64
	collation                                                                              string
	filled                                                                                 int
	unordered, lastSeqOff                                                                  int
	stored, storedDiffering, fieldsDiffering                                               int
	storedFilled, fieldsFilled, chainsFilled                                               bool
	databaseBytes                                                                          int64
	took                                                                                   time.Duration
}

func (c readCorpusCensus) String() string {
	return fmt.Sprintf("corpus: %d issues, %d live priorities and %d gone, %d issues that advance a priority, %d of them by a relation of their own, %d asserted relations, "+
		"the walk %d rows down %d levels for %d (issue, priority) pairs, the largest priority %d members and the smallest %d, "+
		"%d parked issues that advance a priority, %d open issues in flight under no priority, %d of the relations' own issues open in backlog or icebox; "+
		"%d events, per issue median %d, mean %.2f, at most %d; "+
		"issues %d heap pages and %d TOAST pages, %.0f bytes a row (pg_column_size), keys compared under %s; "+
		"the fill wrote the newest-event pair of %d issues; %d issues whose events do not rise in created_at with seq, "+
		"%d whose last_seq is not their newest seq; priority_members holds %d pairs of live priorities, %d differing from the walk's, its fill done %t, "+
		"%d rows whose stored fields are not their issue's, the fill of its fields done %t, the fill of its chains done %t; "+
		"the database %.2f GiB (pg_database_size); written in %s",
		c.issues, c.livePriorities, c.gonePriorities, c.advancing, c.stating, c.relations,
		c.walkRows, c.deepest, c.pairs, c.largestPriority, c.smallestPriority,
		c.parked, c.unplaced, c.backlogSeeds,
		c.events, c.eventsMedian, c.eventsMean, c.eventsMost,
		c.heapPages, c.toastPages, c.rowBytes, c.collation, c.filled,
		c.unordered, c.lastSeqOff, c.stored, c.storedDiffering, c.storedFilled,
		c.fieldsDiffering, c.fieldsFilled, c.chainsFilled,
		float64(c.databaseBytes)/(1<<30), c.took.Round(time.Second))
}

// hold stops the test where a count is not the one R1 names: a reading over a corpus that is not
// production's shape is a reading of another corpus. Every count is held exactly but four: the
// three widths are held as floors, for the reason their constants give, and the most events an
// issue holds as a ceiling. The stored membership is held to the walk's pairs with no pair, and
// no pair's `own`, differing, and its fill to done, so the read reads it, the fields each row
// stores to its issue's with no row differing, and their fill to done, so the read reads them, and
// the fill of the chains to done, without which the read walks (priorityMembersChainFilled). The
// total events, the collation the keys are compared under and the database's size are read and
// printed (String) and held to nothing.
func (c readCorpusCensus) hold(t *testing.T) {
	t.Helper()
	faults := []string{}
	for _, count := range []struct {
		what      string
		got, want int
	}{
		{"issues", c.issues, readCorpusIssues},
		{"live priorities", c.livePriorities, readCorpusLivePriorities},
		{"priorities that have gone", c.gonePriorities, readCorpusGonePriorities},
		{"issues that advance a priority", c.advancing, readCorpusAdvancing},
		{"issues that advance one by a relation of their own", c.stating, readCorpusStating},
		{"asserted relations of the live priorities", c.relations, readCorpusRelations},
		{"rows in the walk from those relations", c.walkRows, readCorpusWalkRows},
		{"levels below the issue that states its relation", c.deepest, readCorpusDepth},
		{"pairs of an issue and a priority", c.pairs, readCorpusPairs},
		{"members of the largest priority", c.largestPriority, readCorpusLargestPriority},
		{"members of the smallest priority", c.smallestPriority, readCorpusSmallestPriority},
		{"parked issues that advance a priority", c.parked, readCorpusParked},
		{"open issues in flight under no priority", c.unplaced, readCorpusUnplaced},
		{"relations' own issues open in backlog or icebox", c.backlogSeeds, readCorpusBacklogSeeds},
		{"events per issue at the median", c.eventsMedian, readCorpusEventsMedian},
		{"events per issue on average, rounded", int(math.Round(c.eventsMean)), readCorpusEventsMean},
		{"issues whose newest-event pair the fill wrote", c.filled, len(readCorpusProjects)},
		{"issues whose events do not rise in created_at with seq", c.unordered, 0},
		{"issues whose last_seq is not their newest seq", c.lastSeqOff, 0},
		{"pairs of a live priority priority_members holds", c.stored, readCorpusPairs},
		{"pairs priority_members holds otherwise than the walk", c.storedDiffering, 0},
		{"rows of priority_members whose stored fields are not their issue's", c.fieldsDiffering, 0},
	} {
		if count.got != count.want {
			faults = append(faults, fmt.Sprintf("%d %s, want %d", count.got, count.what, count.want))
		}
	}
	for _, least := range []struct {
		what      string
		got, want float64
	}{
		{"heap pages of issues", float64(c.heapPages), readCorpusHeapPagesLeast},
		{"TOAST pages of issues", float64(c.toastPages), readCorpusToastPagesLeast},
		{"bytes an issues row", c.rowBytes, readCorpusRowBytesLeast},
	} {
		if least.got < least.want {
			faults = append(faults, fmt.Sprintf("%.0f %s, want at least %.0f", least.got, least.what, least.want))
		}
	}
	if c.eventsMost > readCorpusEventsMost {
		faults = append(faults, fmt.Sprintf("an issue of %d events, want at most %d", c.eventsMost, readCorpusEventsMost))
	}
	if !c.storedFilled {
		faults = append(faults, "the fill of priority_members not done, want done, so the read reads the stored membership")
	}
	if !c.fieldsFilled {
		faults = append(faults, "the fill of the fields of priority_members not done, want done, so the read reads the stored fields")
	}
	if !c.chainsFilled {
		faults = append(faults, "the fill of the chains of priority_members not done, want done, so the read reads the stored membership rather than walk")
	}
	if len(faults) > 0 {
		t.Fatalf("the corpus holds %s: it is not production's shape", strings.Join(faults, "; "))
	}
}

// readCorpusCensusQuery reads the census. The members are read by a walk of its own, which is the
// walk the read makes: the newest tuple of each pair of an issue and a live priority, kept when it
// asserts the relation, and every issue below one of those down the parent links. Its rows are the
// walk's rows and its distinct pairs the read's members, so the census holds the shape the
// readings are of. The stored membership is priority_members' rows of a live priority and an
// issue, each with its `own`, set against the walk's pairs of an issue, each owned where the
// issue states the priority itself, in both directions (`walked` and `kept`). The widths are what
// pg_class holds after the vacuum and what pg_column_size reads of each row, and the collation is
// the database's own, which every comparison of two keys in the walk runs under.
const readCorpusCensusQuery = `with recursive stated as (
	select newest.from_id as key, newest.to_id as priority
	from (
		select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.asserted
		from priority_tuples t
		where t.from_kind = 'issue' and t.kind = 'advances' and t.to_kind = 'priority'
		order by t.from_id, t.to_id, t.seq desc
	) newest
	join priority_nodes live on live.kind = 'priority' and live.id = newest.to_id and live.state = 'live'
	where newest.asserted
), spread as (
	select key, priority, 0 as depth from stated
	union all
	select c.key, s.priority, s.depth + 1 from spread s join issues c on c.parent_key = s.key where s.depth < 32
), pairs as (
	select distinct key, priority from spread
), per_priority as (
	select priority, count(*) as members from pairs group by priority
), per_issue as (
	select issue_key, count(*) as events, max(seq) as newest from events where issue_key is not null group by issue_key
), walked as (
	select p.key, p.priority, exists (select 1 from stated s where s.key = p.key and s.priority = p.priority) as own
	from pairs p join issues i on i.key = p.key
), kept as (
	select m.issue_key as key, m.priority_id as priority, m.own
	from priority_members m
	join priority_nodes live on live.kind = 'priority' and live.id = m.priority_id and live.state = 'live'
	join issues i on i.key = m.issue_key
)
select (select count(*) from issues),
       (select count(*) from priority_nodes where kind = 'priority' and state = 'live'),
       (select count(*) from priority_nodes where kind = 'priority' and state <> 'live'),
       (select count(distinct key) from pairs),
       (select count(distinct key) from stated),
       (select count(*) from stated),
       (select coalesce(max(depth), 0) from spread),
       (select count(*) from spread),
       (select count(*) from pairs),
       (select coalesce(max(members), 0) from per_priority),
       (select coalesce(min(members), 0) from per_priority),
       (select count(distinct p.key) from pairs p join issues i on i.key = p.key
        where i.closed_at is null and i.status in ('backlog', 'icebox')),
       (select count(*) from issues i
        where i.closed_at is null and i.status in ('in_progress', 'testing', 'needs_review', 'retro')
          and not exists (select 1 from pairs p where p.key = i.key)),
       (select count(distinct s.key) from stated s join issues i on i.key = s.key
        where i.closed_at is null and i.status in ('backlog', 'icebox')),
       (select coalesce(sum(events), 0)::bigint from per_issue),
       (select percentile_disc(0.5) within group (order by events) from per_issue),
       (select avg(events)::float8 from per_issue),
       (select max(events) from per_issue),
       (select relpages from pg_class where relname = 'issues'),
       (select coalesce((select relpages from pg_class where oid = (select reltoastrelid from pg_class where relname = 'issues')), 0)),
       (select avg(pg_column_size(i.*))::float8 from issues i),
       (select datcollate || ' (' || case datlocprovider when 'c' then 'libc' when 'i' then 'icu' when 'b' then 'builtin'
                                     else datlocprovider::text end || ')'
        from pg_database where datname = current_database()),
       (select count(distinct issue_key) from (
          select issue_key, created_at <= lag(created_at) over (partition by issue_key order by seq) as early
          from events where issue_key is not null) ordered where ordered.early),
       (select count(*) from issues i left join per_issue p on p.issue_key = i.key
        where i.last_seq <> coalesce(p.newest, 0) or coalesce(p.events, 0) <> coalesce(p.newest, 0)),
       (select count(*) from kept),
       (select count(*) from ((select * from walked except select * from kept)
                              union all (select * from kept except select * from walked)) differing),
       (select done from priority_members_fill),
       (` + priorityMembersFieldsDifferingCount + `),
       (select done from priority_members_fields_fill),
       (select done from priority_members_chain_fill),
       pg_database_size(current_database())`

func readCorpusCensusOf(t *testing.T, database *store.Store) readCorpusCensus {
	t.Helper()
	var c readCorpusCensus
	if err := database.Pool.QueryRow(context.Background(), readCorpusCensusQuery).Scan(
		&c.issues, &c.livePriorities, &c.gonePriorities, &c.advancing, &c.stating, &c.relations, &c.deepest,
		&c.walkRows, &c.pairs, &c.largestPriority, &c.smallestPriority, &c.parked, &c.unplaced, &c.backlogSeeds,
		&c.events, &c.eventsMedian, &c.eventsMean, &c.eventsMost,
		&c.heapPages, &c.toastPages, &c.rowBytes, &c.collation,
		&c.unordered, &c.lastSeqOff, &c.stored, &c.storedDiffering, &c.storedFilled,
		&c.fieldsDiffering, &c.fieldsFilled, &c.chainsFilled, &c.databaseBytes); err != nil {
		t.Fatalf("read the corpus's counts: %v", err)
	}
	return c
}

// readCorpusLargestProjects is the n projects of database holding the most issues, the largest
// first.
func readCorpusLargestProjects(t *testing.T, database *store.Store, n int) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select project_key from issues group by project_key order by count(*) desc, project_key limit $1`, n)
	if err != nil {
		t.Fatalf("read the largest projects: %v", err)
	}
	defer rows.Close()
	projects := []string{}
	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			t.Fatalf("read a project: %v", err)
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil || len(projects) != n {
		t.Fatalf("read %d of the %d largest projects: %v", len(projects), n, err)
	}
	return projects
}

// readCorpusAnswerFaults is every way body, the full read's answer or the summary's with no
// project named, differs from what the corpus at multiple 1 was built to answer: a timing or a
// comparison of a wrong answer shows nothing.
func readCorpusAnswerFaults(body displaymodel.Priorities, summary bool) []string {
	return readCorpusAnswerFaultsAt(body, summary, 1)
}

// readCorpusAnswerFaultsAt is readCorpusAnswerFaults over the corpus written at multiple
// (writePrioritiesReadCorpus): each count of work multiple times the corpus's, the priorities and
// the fault rows each answer lists as many as at multiple 1.
func readCorpusAnswerFaultsAt(body displaymodel.Priorities, summary bool, multiple int) []string {
	faults := []string{}
	if want := multiple * readCorpusUnplaced; body.WorkUnderNoPriority.Count != want {
		faults = append(faults, fmt.Sprintf("%d issues in flight under no priority, want %d", body.WorkUnderNoPriority.Count, want))
	}
	if want := multiple * readCorpusBacklog; body.PriorityWorkParked.Count != want {
		faults = append(faults, fmt.Sprintf("%d issues in backlog or icebox that state a priority no issue above them carries, want %d",
			body.PriorityWorkParked.Count, want))
	}
	if summary {
		if len(body.Priorities) != 0 || len(body.WorkUnderNoPriority.Issues) != 0 || len(body.PriorityWorkParked.Issues) != 0 {
			faults = append(faults, fmt.Sprintf("%d priorities and %d and %d fault rows, want none of them in a summary",
				len(body.Priorities), len(body.WorkUnderNoPriority.Issues), len(body.PriorityWorkParked.Issues)))
		}
		return faults
	}
	if len(body.Priorities) != readCorpusLivePriorities {
		faults = append(faults, fmt.Sprintf("%d priorities, want %d", len(body.Priorities), readCorpusLivePriorities))
	}
	open := map[string]int{}
	claimed, asks, closed, undated := 0, 0, 0, 0
	for _, row := range body.Priorities {
		for status, count := range row.Work.ByStatus {
			open[status] += count
		}
		claimed += row.Work.Claimed
		asks += row.Work.OpenAsks
		closed += row.Work.ClosedLast7Days
		if row.Work.NewestEventAt == nil {
			undated++
		}
	}
	for _, status := range model.IssueStatuses {
		if want := multiple * readCorpusOpenPairs[status]; open[status] != want {
			faults = append(faults, fmt.Sprintf("%d open pairs in %s, want %d", open[status], status, want))
		}
	}
	for _, count := range []struct {
		what      string
		got, want int
	}{
		{"claimed pairs", claimed, multiple * readCorpusClaimed},
		{"open asks", asks, multiple * readCorpusOpenAsks},
		{"pairs closed in the last seven days", closed, multiple * readCorpusClosedRecently},
		{"priorities with no newest event", undated, 0},
		{"issues in flight under no priority by project", sumCounts(body.WorkUnderNoPriority.ByProject), multiple * readCorpusUnplaced},
		{"pairs in backlog or icebox by priority", sumCounts(body.PriorityWorkParked.ByPriority), multiple * readCorpusBacklogPairs},
		{"rows of work in flight under no priority", len(body.WorkUnderNoPriority.Issues), priorityFaultRows},
		{"rows of work in backlog or icebox", len(body.PriorityWorkParked.Issues), priorityFaultRows},
	} {
		if count.got != count.want {
			faults = append(faults, fmt.Sprintf("%d %s, want %d", count.got, count.what, count.want))
		}
	}
	return faults
}

// holdReadCorpusAnswer fails the test where body, form's answer with no project named, is not
// what the corpus was built to answer (readCorpusAnswerFaults); who names the read that answered.
func holdReadCorpusAnswer(t *testing.T, body displaymodel.Priorities, form prioritiesReadForm, who string) {
	t.Helper()
	if faults := readCorpusAnswerFaults(body, form.summary); len(faults) > 0 {
		t.Errorf("%s answers %s with no project named: %s", who, form.called, strings.Join(faults, "; "))
	}
}

func sumCounts(counts map[string]int) int {
	total := 0
	for _, count := range counts {
		total += count
	}
	return total
}

// TestBuildThePrioritiesReadCorpusInto builds the seed scripts/e2e/dispatch-priorities-both-forms.sh
// serves and reads, the corpus of production's counts at multiple 1, into the database
// DISPATCH_PRIORITIES_CORPUS_URL names, which its caller made empty: buildPrioritiesReadCorpus
// migrates it, writes the corpus, runs the fills of priority_members and settles it. The database
// stays when the test ends. It prints the corpus's census and fails where a count differs from the
// corpus's (readCorpusCensus.hold): 17,646 issues, 14 live priorities, 11,225 issues that advance
// a priority, 899 of them by their own relation and 12,273 pairs, among the rest.
func TestBuildThePrioritiesReadCorpusInto(t *testing.T) {
	// Not parallel: buildPrioritiesReadCorpus writes readCorpusBuilt, a package variable every clone of the corpus's template reads.
	databaseURL := os.Getenv("DISPATCH_PRIORITIES_CORPUS_URL")
	if databaseURL == "" {
		t.Skip("DISPATCH_PRIORITIES_CORPUS_URL names no database to build the seed into; scripts/e2e/dispatch-priorities-both-forms.sh names one")
	}
	if err := buildPrioritiesReadCorpus(t, databaseURL); err != nil {
		t.Fatalf("build the seed: %v", err)
	}
	t.Log(readCorpusBuilt)
	readCorpusBuilt.hold(t)
}

// TestThePrioritiesReadCorpusAnswerFileHoldsItsCounts holds the answers a server built from this
// tree gave over the seed TestBuildThePrioritiesReadCorpusInto builds to the counts the seed was
// built to answer (readCorpusAnswerFaults), so scripts/e2e/dispatch-priorities-both-forms.sh times
// no wrong answer. The file DISPATCH_PRIORITIES_ANSWER_FILE names is one JSON object whose keys are
// the names of the read's two forms (prioritiesReadForms), full and summary, each holding the body
// of the first answer of that form with no project named, GET /api/v1/priorities and GET
// /api/v1/priorities?summary=true. The test fails on a form the file leaves out, on a key that
// names no form, and on each count an answer holds otherwise than the seed.
func TestThePrioritiesReadCorpusAnswerFileHoldsItsCounts(t *testing.T) {
	t.Parallel()
	path := os.Getenv("DISPATCH_PRIORITIES_ANSWER_FILE")
	if path == "" {
		t.Skip("DISPATCH_PRIORITIES_ANSWER_FILE names no file of answers over the seed; scripts/e2e/dispatch-priorities-both-forms.sh names one")
	}
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the answers over the seed: %v", err)
	}
	var answers map[string]json.RawMessage
	if err := json.Unmarshal(text, &answers); err != nil {
		t.Fatalf("decode %s as one object of answers by form: %v", path, err)
	}
	forms := map[string]bool{}
	for _, form := range prioritiesReadForms {
		forms[form.name] = true
		answer, held := answers[form.name]
		if !held {
			t.Errorf("%s holds no answer of %s under %q", path, form.called, form.name)
			continue
		}
		var body displaymodel.Priorities
		if err := json.Unmarshal(answer, &body); err != nil {
			t.Errorf("decode the answer of %s in %s: %v", form.called, path, err)
			continue
		}
		holdReadCorpusAnswer(t, body, form, "the server over the seed")
	}
	for _, key := range slices.Sorted(maps.Keys(answers)) {
		if !forms[key] {
			t.Errorf("%s holds an answer under %q, which names no form of the read", path, key)
		}
	}
}
