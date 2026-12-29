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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//go:embed testdata/priorities-read-corpus.sql
var prioritiesReadCorpusSQL string

var readCorpusProjects = []string{
	"PRDA", "PRDB", "PRDC", "PRDD", "PRDE", "PRDF", "PRDG", "PRDH", "PRDI", "PRDJ", "PRDK", "PRDL",
	"PRDM", "PRDN", "PRDO", "PRDP", "PRDQ", "PRDR", "PRDS", "PRDT", "PRDU", "PRDV", "PRDW",
}

var readCorpusEmptyProjects = []string{"PRDX", "PRDY"}

const (
	readCorpusIssues           = 17646
	readCorpusLivePriorities   = 14
	readCorpusGonePriorities   = 6
	readCorpusAdvancing        = 11225
	readCorpusStating          = 899
	readCorpusRelations        = 899
	readCorpusDepth            = 10
	readCorpusWalkRows         = 13657
	readCorpusPairs            = 12273
	readCorpusLargestPriority  = 2977
	readCorpusSmallestPriority = 4
	readCorpusParked           = 991
	readCorpusBacklogSeeds     = 255
	readCorpusEventsMedian     = 15
	readCorpusEventsMean       = 44
	readCorpusEventsMost       = 500
	readCorpusHeapPagesLeast   = 3200
	readCorpusToastPagesLeast  = 11000
	readCorpusRowBytesLeast    = 5000
)

const readCorpusUnplaced = 214

var readCorpusOpenPairs = map[string]int{
	"in_progress": 1388, "todo": 952, "backlog": 811, "triage": 297, "icebox": 282, "needs_review": 278, "testing": 152, "retro": 57,
}

const (
	readCorpusClaimed        = 590
	readCorpusOpenAsks       = 77
	readCorpusClosedRecently = 2040
	readCorpusBacklog        = 225
	readCorpusBacklogPairs   = 225
)

const prioritiesReadReads = 200
const prioritiesReadQuantile = 0.9

type readCorpus struct {
	database *store.Store
	census   readCorpusCensus
}

const readCorpusTemplate = "the priorities read's corpus of production's counts (buildPrioritiesReadCorpus)"

func prioritiesReadFullHistory() bool {
	return os.Getenv(benchtime.TimingEnv) != "" || os.Getenv(appendCostEnv) == "1"
}

var readCorpusBuilt readCorpusCensus

func seedPrioritiesReadCorpus(t *testing.T) readCorpus {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{
		Key: readCorpusTemplate,
		Fill: func(ctx context.Context, database *store.Store) error {
			return buildPrioritiesReadCorpus(t, ctx, database)
		},
	})
	return readCorpus{database: withJITOff(t, database), census: readCorpusBuilt}
}

func buildPrioritiesReadCorpus(t *testing.T, ctx context.Context, database *store.Store) error {
	t.Helper()
	began := time.Now()
	return populatePrioritiesReadCorpus(t, ctx, database, 1, prioritiesReadFullHistory(), func(database *store.Store, owed int) {
		readCorpusBuilt = readCorpusCensusOf(t, database)
		readCorpusBuilt.filled = owed
		readCorpusBuilt.took = time.Since(began)
	})
}

func writePrioritiesReadCorpus(t *testing.T, databaseURL string, multiple int, inspect func(*store.Store, int)) error {
	t.Helper()
	ctx := t.Context()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the corpus's template: %w", err)
	}
	defer database.Pool.Close()
	var tables int
	var first string
	if err := database.Pool.QueryRow(ctx, `
		select count(*), coalesce(min(relname::text), '') from pg_class
		where relnamespace = 'public'::regnamespace and relkind in ('r', 'p')`).Scan(&tables, &first); err != nil {
		return fmt.Errorf("read the tables of the corpus's database: %w", err)
	}
	if tables > 0 {
		return fmt.Errorf("the public schema of the corpus's database holds %d tables, %s among them: name an empty database", tables, first)
	}
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate the corpus's template: %w", err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		return fmt.Errorf("build the search indexes on the corpus's template: %w", err)
	}
	return populatePrioritiesReadCorpus(t, ctx, database, multiple, true, inspect)
}

// TestThePrioritiesReadCorpusRefusesADatabaseInUse gives the corpus's builder a database whose
// public schema holds one table, as TestBuildThePrioritiesReadCorpusInto gives it the one that
// DISPATCH_PRIORITIES_CORPUS_URL names. The builder answers with an error that names the table, and
// the database holds the same relations, extensions and rows after it as before.
func TestThePrioritiesReadCorpusRefusesADatabaseInUse(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url := storetest.Empty(t)
	connection, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect to the database in use: %v", err)
	}
	defer func() { _ = connection.Close(context.WithoutCancel(ctx)) }()
	if _, err := connection.Exec(ctx, `create table in_use (note text); insert into in_use values ('kept')`); err != nil {
		t.Fatalf("put the database in use: %v", err)
	}
	contents := func() (held string) {
		if err := connection.QueryRow(ctx, `
			select concat_ws('; ',
			       (select string_agg(relnamespace::regnamespace || '.' || relname, ' ' order by relnamespace, relname) from pg_class
			        where relnamespace not in ('pg_catalog'::regnamespace, 'information_schema'::regnamespace, 'pg_toast'::regnamespace)),
			       (select string_agg(extname, ' ' order by extname) from pg_extension),
			       (select string_agg(note, ' ') from in_use))`).Scan(&held); err != nil {
			t.Fatalf("read what the database holds: %v", err)
		}
		return held
	}
	before := contents()
	err = writePrioritiesReadCorpus(t, url, 1, func(*store.Store, int) {})
	if err == nil || !strings.Contains(err.Error(), "in_use") {
		t.Errorf("the corpus's builder answered %v for a database that holds the table in_use, want a refusal that names it", err)
	}
	if after := contents(); after != before {
		t.Errorf("the refused database holds %.300s, want what it held before: %s", after, before)
	}
}

func populatePrioritiesReadCorpus(t *testing.T, ctx context.Context, database *store.Store, multiple int, fullHistory bool, inspect func(*store.Store, int)) error {
	t.Helper()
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
	for _, project := range readCorpusEmptyProjects {
		projectRows = append(projectRows, seededProject(project, 0, at))
	}
	copySeededRows(t, database, "projects", seededProjectColumns, projectRows)
	copySeededRows(t, database, "issues", seededIssueColumns, issueRows)
	copySeededRows(t, database, "events", seededEventColumns, eventRows)

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("take the connection the corpus is written on: %w", err)
	}
	if _, err := connection.Exec(ctx,
		`select set_config('priorities_read_corpus.projects', $1, false),
		        set_config('priorities_read_corpus.full_history', $2, false)`,
		strings.Join(readCorpusProjects, ","), strconv.FormatBool(fullHistory)); err != nil {
		connection.Release()
		return fmt.Errorf("configure the priorities corpus: %w", err)
	}
	if multiple != 1 {
		if _, err := connection.Exec(ctx, `select set_config('priorities_read_corpus.multiple', $1, false)`, fmt.Sprint(multiple)); err != nil {
			connection.Release()
			return fmt.Errorf("set the corpus multiple: %w", err)
		}
	}
	if err := storetest.WithoutStatementTimeout(ctx, connection, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, prioritiesReadCorpusSQL)
		return err
	}); err != nil {
		connection.Release()
		return fmt.Errorf("write the corpus (testdata/priorities-read-corpus.sql): %w", err)
	}
	connection.Release()
	owed := newestEventPairsOwed(t, database)
	fillNewestEventPairs(t, database)
	settleSpeedCorpus(t, database)
	if err := requireReadCorpusTriggersOn(ctx, database); err != nil {
		return err
	}
	inspect(database, owed)
	return nil
}

// readCorpusTriggers are the per-row triggers testdata/priorities-read-corpus.sql turns off while it
// writes and on again before its one recompute of priority_members and issue_resolved, by table.
var readCorpusTriggers = [][2]string{
	{"issues", "issues_priority_members_insert"},
	{"issues", "issues_issue_resolved_insert"},
	{"priority_tuples", "priority_tuples_priority_members"},
}

// requireReadCorpusTriggersOn refuses the corpus unless pg_trigger holds each of readCorpusTriggers
// on its table, enabled as its migration made it (tgenabled 'O'). Every test clones the corpus, and
// a trigger left off would let priority_members and issue_resolved fall behind the writes it makes.
func requireReadCorpusTriggersOn(ctx context.Context, database *store.Store) error {
	tables, names := make([]string, len(readCorpusTriggers)), make([]string, len(readCorpusTriggers))
	for index, trigger := range readCorpusTriggers {
		tables[index], names[index] = trigger[0], trigger[1]
	}
	rows, err := database.Pool.Query(ctx, `
		select c.relname::text, t.tgname::text, t.tgenabled::text
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public'
			and (c.relname::text, t.tgname::text) in (select * from unnest($1::text[], $2::text[]))`, tables, names)
	if err != nil {
		return fmt.Errorf("read the corpus's triggers: %w", err)
	}
	enabled := map[[2]string]string{}
	for rows.Next() {
		var table, name, state string
		if err := rows.Scan(&table, &name, &state); err != nil {
			rows.Close()
			return fmt.Errorf("read a trigger of the corpus: %w", err)
		}
		enabled[[2]string{table, name}] = state
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the corpus's triggers: %w", err)
	}
	faults := []string{}
	for _, trigger := range readCorpusTriggers {
		switch state, found := enabled[trigger]; {
		case !found:
			faults = append(faults, fmt.Sprintf("%s on %s is missing", trigger[1], trigger[0]))
		case state != "O":
			faults = append(faults, fmt.Sprintf("%s on %s has tgenabled %q", trigger[1], trigger[0], state))
		}
	}
	if len(faults) > 0 {
		return fmt.Errorf("the corpus's triggers are not as their migrations made them (tgenabled 'O'): %s", strings.Join(faults, "; "))
	}
	return nil
}

func newestEventPairsOwed(t *testing.T, database *store.Store) int {
	t.Helper()
	var owed int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from issues where last_seq > 0 and last_event_at_seq is distinct from last_seq`).Scan(&owed); err != nil {
		t.Fatalf("count the rows the fill is to write: %v", err)
	}
	return owed
}

func withJITOff(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["jit"] = "off"
	})
}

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
		"%d whose last_seq is not their newest seq; priority_members holds %d pairs of live priorities, %d differing from the walk's, "+
		"%d rows whose stored fields are not their issue's; "+
		"the database %.2f GiB (pg_database_size); written in %s",
		c.issues, c.livePriorities, c.gonePriorities, c.advancing, c.stating, c.relations,
		c.walkRows, c.deepest, c.pairs, c.largestPriority, c.smallestPriority,
		c.parked, c.unplaced, c.backlogSeeds,
		c.events, c.eventsMedian, c.eventsMean, c.eventsMost,
		c.heapPages, c.toastPages, c.rowBytes, c.collation, c.filled,
		c.unordered, c.lastSeqOff, c.stored, c.storedDiffering, c.fieldsDiffering,
		float64(c.databaseBytes)/(1<<30), c.took.Round(time.Second))
}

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
	if prioritiesReadFullHistory() || os.Getenv("DISPATCH_PRIORITIES_CORPUS_URL") != "" {
		if c.eventsMedian != readCorpusEventsMedian || int(math.Round(c.eventsMean)) != readCorpusEventsMean || c.eventsMost > readCorpusEventsMost {
			faults = append(faults, fmt.Sprintf("events per issue: median %d, mean %.2f and max %d; want %d, about %d and at most %d",
				c.eventsMedian, c.eventsMean, c.eventsMost, readCorpusEventsMedian, readCorpusEventsMean, readCorpusEventsMost))
		}
	} else if c.events <= c.issues*2 || c.eventsMost != 4 {
		faults = append(faults, fmt.Sprintf("%d events across %d issues, at most %d per issue; want creation and subsequent changes, with the longest histories of four",
			c.events, c.issues, c.eventsMost))
	}
	if len(faults) > 0 {
		t.Fatalf("the corpus holds %s: it is not production's shape", strings.Join(faults, "; "))
	}
}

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
       pg_database_size(current_database())`

func readCorpusCensusOf(t *testing.T, database *store.Store) readCorpusCensus {
	t.Helper()
	var c readCorpusCensus
	if err := database.Pool.QueryRow(context.Background(), readCorpusCensusQuery).Scan(
		&c.issues, &c.livePriorities, &c.gonePriorities, &c.advancing, &c.stating, &c.relations, &c.deepest,
		&c.walkRows, &c.pairs, &c.largestPriority, &c.smallestPriority, &c.parked, &c.unplaced, &c.backlogSeeds,
		&c.events, &c.eventsMedian, &c.eventsMean, &c.eventsMost,
		&c.heapPages, &c.toastPages, &c.rowBytes, &c.collation,
		&c.unordered, &c.lastSeqOff, &c.stored, &c.storedDiffering, &c.databaseBytes); err != nil {
		t.Fatalf("read the corpus's counts: %v", err)
	}
	members, err := graphcensus.CensusPriorityMembers(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("take the census of the corpus's priority_members: %v", err)
	}
	c.fieldsDiffering = int(members.FieldsDiffering)
	return c
}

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

func readCorpusAnswerFaults(body displaymodel.Priorities, summary bool) []string {
	return readCorpusAnswerFaultsAt(body, summary, 1)
}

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

// TestBuildThePrioritiesReadCorpusInto builds the seed a server is timed over, the corpus of
// production's counts at multiple 1, into the database DISPATCH_PRIORITIES_CORPUS_URL names:
// writePrioritiesReadCorpus refuses one whose public schema holds a table, and migrates an empty one,
// writes the corpus and settles it.
// The database stays when the test ends. It prints the corpus's census and fails where a count
// differs from the corpus's (readCorpusCensus.hold): 17,646 issues, 14 live priorities, 11,225
// issues that advance a priority, 899 of them by their own relation and 12,273 pairs, among the
// rest.
func TestBuildThePrioritiesReadCorpusInto(t *testing.T) {
	// Not parallel: this test writes readCorpusBuilt, a package variable every clone of the corpus's template reads.
	databaseURL := os.Getenv("DISPATCH_PRIORITIES_CORPUS_URL")
	if databaseURL == "" {
		t.Skip("DISPATCH_PRIORITIES_CORPUS_URL names no database to build the seed into")
	}
	began := time.Now()
	if err := writePrioritiesReadCorpus(t, databaseURL, 1, func(database *store.Store, owed int) {
		readCorpusBuilt = readCorpusCensusOf(t, database)
		readCorpusBuilt.filled = owed
		readCorpusBuilt.took = time.Since(began)
	}); err != nil {
		t.Fatalf("build the seed: %v", err)
	}
	t.Log(readCorpusBuilt)
	readCorpusBuilt.hold(t)
}

// TestThePrioritiesReadCorpusAnswerFileHoldsItsCounts holds the answers a server built from this
// tree gave over the seed TestBuildThePrioritiesReadCorpusInto builds to the counts the seed was
// built to answer (readCorpusAnswerFaults), so no wrong answer is timed. The file
// DISPATCH_PRIORITIES_ANSWER_FILE names is one JSON object whose keys are the names of the read's
// two forms (prioritiesReadForms), full and summary, each holding the body of the first answer of
// that form with no project named, GET /api/v1/priorities and GET /api/v1/priorities?summary=true.
// The test fails on a form the file leaves out, on a key that names no form, and on each count an
// answer holds otherwise than the seed.
func TestThePrioritiesReadCorpusAnswerFileHoldsItsCounts(t *testing.T) {
	t.Parallel()
	path := os.Getenv("DISPATCH_PRIORITIES_ANSWER_FILE")
	if path == "" {
		t.Skip("DISPATCH_PRIORITIES_ANSWER_FILE names no file of answers over the seed")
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
