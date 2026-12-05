package store

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// podReleasesIssueSuspendingVersion is the version of the migration this file tests, so a test can
// migrate through everything before it whatever lands beside it.
const podReleasesIssueSuspendingVersion = 20261205224500

// planNode is one node of PostgreSQL's plan as `explain (analyze, buffers, format json)` prints it,
// with the fields this file reads, each of which PostgreSQL printed before 18.
type planNode struct {
	NodeType   string     `json:"Node Type"`
	Relation   string     `json:"Relation Name"`
	Index      string     `json:"Index Name"`
	IndexCond  string     `json:"Index Cond"`
	Loops      float64    `json:"Actual Loops"`
	SharedHit  int64      `json:"Shared Hit Blocks"`
	SharedRead int64      `json:"Shared Read Blocks"`
	Plans      []planNode `json:"Plans"`
}

// tableScan is a node of a plan that reads pod_resumes or pod_releases, with the table it reads.
type tableScan struct {
	planNode
	table string
}

// isIndexScan is whether the node descends an index, which an Actual Loop of it does once.
func (s tableScan) isIndexScan() bool {
	switch s.NodeType {
	case "Index Scan", "Index Only Scan", "Bitmap Index Scan":
		return true
	}
	return false
}

// bounded is whether the node reads its table through an index condition: an index scan with an
// Index Cond, or a Bitmap Heap Scan, whose Bitmap Index Scans are scans of the table themselves.
// A Seq Scan reads the whole table, and an index scan with no Index Cond the whole index.
func (s tableScan) bounded() bool {
	return s.NodeType == "Bitmap Heap Scan" || s.isIndexScan() && s.IndexCond != ""
}

func (s tableScan) String() string {
	using := ""
	if s.Index != "" {
		using = " using " + s.Index
	}
	return fmt.Sprintf("%s on %s%s (Index Cond: %q) x%v", s.NodeType, s.table, using, s.IndexCond, s.Loops)
}

// tableScans is each node under n that reads pod_resumes or pod_releases. A Bitmap Index Scan names
// no table: it reads the one its Bitmap Heap Scan names, which heap carries down to it.
func tableScans(n planNode, heap string, out []tableScan) []tableScan {
	table := n.Relation
	switch n.NodeType {
	case "Bitmap Index Scan", "BitmapAnd", "BitmapOr":
		table = heap
	}
	if (table == "pod_resumes" || table == "pod_releases") && n.NodeType != "BitmapAnd" && n.NodeType != "BitmapOr" {
		out = append(out, tableScan{planNode: n, table: table})
	}
	below := ""
	switch n.NodeType {
	case "Bitmap Heap Scan":
		below = n.Relation
	case "BitmapAnd", "BitmapOr":
		below = table
	}
	for _, child := range n.Plans {
		out = tableScans(child, below, out)
	}
	return out
}

// readMeasure is one call of a form of podResumesWithoutAFirstTurn on project legion: the shared
// blocks the call read, hit or not, from the top node of its plan; its index descents on
// pod_resumes and pod_releases, the Actual Loops of its index scans of the two; each of its scans
// of the two; and the ids the read itself answers.
type readMeasure struct {
	blocks   int64
	descents int64
	scans    []tableScan
	ids      []int64
}

// unbounded is each scan of the measured plan that reads its table through no index condition.
func (m readMeasure) unbounded() []tableScan {
	var out []tableScan
	for _, scan := range m.scans {
		if !scan.bounded() {
			out = append(out, scan)
		}
	}
	return out
}

// measureResumesRead explains the form of podResumesWithoutAFirstTurn that unmarked names, with
// the arguments the read binds, and reads the form's answer through the read itself:
// StuckPodResumes for the stuck form, UnfinishedPodResumesTx for the unfinished one.
//
// It first analyzes and vacuums pod_releases and pod_resumes. ANALYZE gives the planner the
// tables' sizes, from every row: the seed keeps each table under the 30,000 rows ANALYZE samples
// at the default statistics target, so the statistics, and the plan they choose, are the same at
// each run. VACUUM marks the pages all-visible, which lets an index-only scan of pod_releases
// leave the heap alone. It marks no page all-visible while the commit of a row's writer, or of any
// transaction that shares the writer's slot of the commit log (an ANALYZE's, say), is not yet
// flushed, which on a server that commits asynchronously (synchronous_commit off) is a moment
// after the commit, so it runs again until every page of both tables is marked: a page left out
// would read its heap at every descent onto it, which no index level explains.
func measureResumesRead(t *testing.T, st *Store, unmarked bool, bound time.Time) readMeasure {
	t.Helper()
	ctx := t.Context()
	// VACUUM runs in no transaction, so it goes to the pool, whose Exec with no argument sends it
	// alone over the simple protocol. ANALYZE commits before the first VACUUM, and a VACUUM commits
	// nothing, so a VACUUM that runs again waits for no commit of this measure's own.
	if _, err := st.Pool().Exec(ctx, `analyze pod_releases, pod_resumes`); err != nil {
		t.Fatalf("analyze pod_releases and pod_resumes: %v", err)
	}
	testwait.Eventually(t, "VACUUM marks every page of pod_releases and pod_resumes all-visible", func() bool {
		if _, err := st.Pool().Exec(ctx, `vacuum pod_releases, pod_resumes`); err != nil {
			t.Fatalf("vacuum pod_releases and pod_resumes: %v", err)
		}
		var whole bool
		if err := st.Pool().QueryRow(ctx, `select bool_and(relallvisible = relpages) from pg_class
			where oid in ('pod_releases'::regclass, 'pod_resumes'::regclass)`).Scan(&whole); err != nil {
			t.Fatalf("read how much of pod_releases and pod_resumes is all-visible: %v", err)
		}
		return whole
	})
	var raw []byte
	if err := st.Pool().QueryRow(ctx, `explain (analyze, buffers, format json) `+podResumesWithoutAFirstTurnQuery(unmarked),
		"legion", bound).Scan(&raw); err != nil {
		t.Fatalf("explain the read (unmarked %t): %v", unmarked, err)
	}
	var plans []struct{ Plan planNode }
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("read the plan (unmarked %t): %d plans, %v\n%s", unmarked, len(plans), err, raw)
	}
	m := readMeasure{blocks: plans[0].Plan.SharedHit + plans[0].Plan.SharedRead, scans: tableScans(plans[0].Plan, "", nil)}
	for _, scan := range m.scans {
		if scan.isIndexScan() {
			m.descents += int64(scan.Loops)
		}
	}
	var resumes []PodResume
	var err error
	if unmarked {
		resumes, err = st.StuckPodResumes(ctx, "legion", bound)
	} else {
		resumes, err = unfinishedResumes(ctx, st, "legion", bound)
	}
	if err != nil {
		t.Fatalf("read the resumes (unmarked %t): %v", unmarked, err)
	}
	for _, resume := range resumes {
		m.ids = append(m.ids, resume.ID)
	}
	return m
}

// seedUnfinishedReads writes on st the base the plan test measures, 1,000 releases and 2,701
// resumes. Project legion has 100 issues, LEGION-1001 up, each with 10 releases that suspended a
// role, at ids from 1,000,001 up so that older releases of the same issues fit below them, and 3
// resumes the reads judge: open, unqueued and with their clocks an hour before woke. The first
// names its issue's newest release; the second names the release before it, which the unfinished
// form leaves out; the third is marked stuck, which the stuck form leaves out. Each issue has 24
// more resumes that a first turn ended, one in 20 a close instead, so open resumes are few enough
// of the table that the planner reads them by pod_resumes_one_open_per_role at this size already.
// A resume of LEGION-1001 that an ended pause held names no release and saw its issue's newest.
// want is each form's answer by those marks, keyed by unmarked.
//
// grow adds ten times the base's rows to each table, rows neither form judges: of resumes, ones a
// first turn or a close ended of the base's issues and of another project, and that project's
// open ones; of releases, older ones of the base's issues, newer ones of 200 other issues of
// legion and another project's. Each table then holds under 30,000 rows (measureResumesRead).
func seedUnfinishedReads(t *testing.T, st *Store, woke time.Time) (want map[bool][]int64, grow func()) {
	t.Helper()
	const (
		issues          = 100
		releasesOfIssue = 10
		judgedOfIssue   = 3
		olderJudged     = 2
		stuckJudged     = 3
		endedOfIssue    = 24
		closedEvery     = 20
		releaseFloor    = 1_000_000
		// newestFloor + i is the newest release of the base's issue i, LEGION-(1000+i).
		newestFloor = releaseFloor + (releasesOfIssue-1)*issues
		// The base's row counts, of which grow adds ten times as many to each table.
		baseReleases = issues * releasesOfIssue
		baseResumes  = issues*(judgedOfIssue+endedOfIssue) + 1
		// grow's resumes: ones the base's issues ended, another project's open ones in otherIssues
		// issues, and the rest that project's ended ones.
		goneOfIssue      = 150
		otherIssues      = 50
		otherOpenOfIssue = 2
		otherGone        = 10*baseResumes - issues*goneOfIssue - otherIssues*otherOpenOfIssue
		// grow's releases: older ones of the base's issues, newer ones of other issues of legion,
		// and the rest another project's, of its otherIssues issues.
		olderOfIssue  = 20
		newerIssues   = 200
		newerOfIssue  = 25
		otherReleases = 10*baseReleases - issues*olderOfIssue - newerIssues*newerOfIssue
	)
	ctx := t.Context()
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	count := func(table string) int {
		t.Helper()
		var n int
		if err := st.Pool().QueryRow(ctx, `select count(*) from `+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		return n
	}
	clock := woke.Add(-time.Hour)
	var pause int64
	if err := st.Pool().QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
		values ('LEGION', $1, 'operator', 'a pause the held resume waited out', $2, 'operator', '') returning id`,
		clock.Add(-time.Hour), clock.Add(-30*time.Minute)).Scan(&pause); err != nil {
		t.Fatalf("record the ended pause: %v", err)
	}
	exec("record the base's releases", `insert into pod_releases (id, project, issue, generation, roles, at)
		select $1::bigint + (k - 1) * $2::int + i, 'legion', 'LEGION-' || (1000 + i), 1, 'implementer',
			$4::timestamptz + k * interval '1 minute'
		from generate_series(1, $3::int) k, generate_series(1, $2::int) i order by k, i`,
		releaseFloor, issues, releasesOfIssue, clock.Add(-24*time.Hour))
	exec("record the base's judged resumes", `insert into pod_resumes (release_id, project, issue, role, kind, at, clock_at, seen_release, stuck)
		select case when j = $4::int then $1::bigint + i - $2::int else $1::bigint + i end, 'legion', 'LEGION-' || (1000 + i),
			'role-' || lpad(j::text, 2, '0'), 'delivery', $5::timestamptz, $5::timestamptz, $1::bigint + i, j = $6::int
		from generate_series(1, $2::int) i, generate_series(1, $3::int) j order by i, j`,
		newestFloor, issues, judgedOfIssue, olderJudged, clock, stuckJudged)
	exec("record the held resume", `insert into pod_resumes (release_id, project, issue, role, kind, at, clock_at, seen_release, pause_id)
		values (0, 'legion', 'LEGION-1001', 'held', 'delivery', $1, $1, $2, $3)`, clock, newestFloor+1, pause)
	exec("record the base's ended resumes", `insert into pod_resumes (release_id, project, issue, role, kind, at, clock_at, seen_release,
			first_turn_at, closed_at)
		select $1::bigint + i, 'legion', 'LEGION-' || (1000 + i), 'ended-' || j, 'delivery', $4::timestamptz, $4::timestamptz, $1::bigint + i,
			case when j % $5::int <> 0 then $4::timestamptz + interval '1 minute' end,
			case when j % $5::int = 0 then $4::timestamptz + interval '1 minute' end
		from generate_series(1, $2::int) i, generate_series(1, $3::int) j order by i, j`,
		newestFloor, issues, endedOfIssue, clock, closedEvery)
	exec("move pod_releases' sequence past the base", `select setval(pg_get_serial_sequence('pod_releases', 'id'), (select max(id) from pod_releases))`)
	if got := count("pod_releases"); got != baseReleases {
		t.Fatalf("the base holds %d releases, want %d", got, baseReleases)
	}
	if got := count("pod_resumes"); got != baseResumes {
		t.Fatalf("the base holds %d resumes, want %d", got, baseResumes)
	}

	marked := func(left string) []int64 {
		t.Helper()
		rows, err := st.Pool().Query(ctx, `select id from pod_resumes
			where role = 'held' or (role like 'role-%' and role <> $1) order by id`, left)
		if err != nil {
			t.Fatalf("read the judged resumes but %s: %v", left, err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			t.Fatalf("read the judged resumes but %s: %v", left, err)
		}
		return ids
	}
	want = map[bool][]int64{
		false: marked(fmt.Sprintf("role-%02d", olderJudged)),
		true:  marked(fmt.Sprintf("role-%02d", stuckJudged)),
	}

	grow = func() {
		t.Helper()
		exec("record the base issues' ended resumes", `insert into pod_resumes (release_id, project, issue, role, kind, at, clock_at,
				seen_release, first_turn_at, closed_at)
			select $1::bigint + i, 'legion', 'LEGION-' || (1000 + i), 'gone-' || j, 'delivery', $4::timestamptz, $4::timestamptz, $1::bigint + i,
				case when j % $5::int <> 0 then $4::timestamptz + interval '1 minute' end,
				case when j % $5::int = 0 then $4::timestamptz + interval '1 minute' end
			from generate_series(1, $2::int) i, generate_series(1, $3::int) j order by i, j`,
			newestFloor, issues, goneOfIssue, clock, closedEvery)
		exec("record another project's open resumes", `insert into pod_resumes (project, issue, role, kind, at, clock_at)
			select 'widgets', 'WIDGETS-' || i, 'role-' || lpad(j::text, 2, '0'), 'delivery', $3::timestamptz, $3::timestamptz
			from generate_series(1, $1::int) i, generate_series(1, $2::int) j order by i, j`,
			otherIssues, otherOpenOfIssue, clock)
		exec("record another project's ended resumes", `insert into pod_resumes (project, issue, role, kind, at, clock_at, first_turn_at, closed_at)
			select 'widgets', 'WIDGETS-' || (n % $2::int + 1), 'gone-' || n, 'delivery', $3::timestamptz, $3::timestamptz,
				case when n % $4::int <> 0 then $3::timestamptz + interval '1 minute' end,
				case when n % $4::int = 0 then $3::timestamptz + interval '1 minute' end
			from generate_series(1, $1::int) n order by n`,
			otherGone, otherIssues, clock, closedEvery)
		exec("record older releases of the base's issues", `insert into pod_releases (id, project, issue, generation, roles, at)
			select (i - 1) * $2::int + k, 'legion', 'LEGION-' || (1000 + i), 1, 'implementer', $3::timestamptz + k * interval '1 second'
			from generate_series(1, $1::int) i, generate_series(1, $2::int) k order by i, k`,
			issues, olderOfIssue, clock.Add(-48*time.Hour))
		exec("record newer releases of other issues of legion", `insert into pod_releases (id, project, issue, generation, roles, at)
			select 2000000 + (k - 1) * $1::int + i, 'legion', 'LEGION-' || (2000 + i), 1, 'implementer', $3::timestamptz + k * interval '1 second'
			from generate_series(1, $2::int) k, generate_series(1, $1::int) i order by k, i`,
			newerIssues, newerOfIssue, clock)
		exec("record another project's releases", `insert into pod_releases (id, project, issue, generation, roles, at)
			select 3000000 + n, 'widgets', 'WIDGETS-' || (n % $2::int + 1), 1, 'implementer', $3::timestamptz + n * interval '1 second'
			from generate_series(1, $1::int) n order by n`,
			otherReleases, otherIssues, clock)
		exec("move pod_releases' sequence past the growth", `select setval(pg_get_serial_sequence('pod_releases', 'id'), (select max(id) from pod_releases))`)
		if got := count("pod_releases"); got != 11*baseReleases {
			t.Fatalf("after the growth pod_releases holds %d rows, want %d: the base's and ten times as many", got, 11*baseReleases)
		}
		if got := count("pod_resumes"); got != 11*baseResumes {
			t.Fatalf("after the growth pod_resumes holds %d rows, want %d: the base's and ten times as many", got, 11*baseResumes)
		}
	}
	return want, grow
}

// 20261205224500 indexes pod_releases on (project, issue, id) where roles is not empty, so the
// unfinished form of podResumesWithoutAFirstTurn reaches each judged resume's issue's newest
// release that suspended a role, and for a held resume a later one, by a descent of an index
// rather than a walk of the table. On a store migrated whole, each form, with the bound the daemon
// gives it, reads no more shared blocks a call after ten times the base's rows that neither form
// judges are added (seedUnfinishedReads) than one more index level for each index descent of its
// plan; every scan of pod_resumes and pod_releases in its plan reads through an Index Cond, at
// both sizes; and its answer is the same at both sizes. The negative control is the store before
// the migration, in the same test and on the same rows: there the unfinished form's blocks grow
// past that allowance, and its plan reads pod_releases through no Index Cond. The stuck form reads
// no release, so it holds to the migrated store's rules on both.
func TestTheUnfinishedReadReachesEachIssuesNewestReleaseByAnIndexFrom20261205224500(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	forms := []struct {
		name     string
		unmarked bool
		bound    time.Time
	}{
		{name: "unfinished", unmarked: false, bound: now},
		{name: "stuck", unmarked: true, bound: now.Add(-10 * time.Minute)},
	}
	for _, schema := range []struct {
		name    string
		indexed bool
		migrate func(t *testing.T, st *Store)
	}{
		{name: "before the migration", migrate: func(t *testing.T, st *Store) {
			migrateThrough(t, st, podReleasesIssueSuspendingVersion-1)
		}},
		{name: "migrated whole", indexed: true, migrate: func(t *testing.T, st *Store) {
			if _, err := st.Migrate(t.Context()); err != nil {
				t.Fatalf("migrate: %v", err)
			}
		}},
	} {
		t.Run(schema.name, func(t *testing.T) {
			t.Parallel()
			st := emptyStore(t)
			schema.migrate(t, st)
			want, grow := seedUnfinishedReads(t, st, now)
			before := map[bool]readMeasure{}
			for _, form := range forms {
				before[form.unmarked] = measureResumesRead(t, st, form.unmarked, form.bound)
			}
			grow()
			for _, form := range forms {
				small, large := before[form.unmarked], measureResumesRead(t, st, form.unmarked, form.bound)
				t.Logf("%s, the %s form: %d shared blocks a call at the base, %d after the growth; %d index descents; scans at the base %v, after the growth %v",
					schema.name, form.name, small.blocks, large.blocks, large.descents, small.scans, large.scans)
				if !reflect.DeepEqual(small.ids, want[form.unmarked]) || !reflect.DeepEqual(large.ids, want[form.unmarked]) {
					t.Errorf("%s, the %s form answers %v at the base and %v after the growth, want %v at both: the growth holds no row the read judges",
						schema.name, form.name, small.ids, large.ids, want[form.unmarked])
				}
				growth := large.blocks - small.blocks
				if !schema.indexed && !form.unmarked {
					if growth <= large.descents {
						t.Errorf("%s, the %s form's blocks grew by %d (%d to %d), within its %d descents: the control proves nothing",
							schema.name, form.name, growth, small.blocks, large.blocks, large.descents)
					}
					if !slices.ContainsFunc(large.unbounded(), func(s tableScan) bool { return s.table == "pod_releases" }) {
						t.Errorf("%s, the %s form's plan reads pod_releases only through an Index Cond (%v): the control proves nothing",
							schema.name, form.name, large.scans)
					}
					continue
				}
				if growth > large.descents {
					t.Errorf("%s, the %s form's blocks grew by %d (%d to %d) over rows it does not judge, past one more level for each of its %d index descents",
						schema.name, form.name, growth, small.blocks, large.blocks, large.descents)
				}
				for size, m := range map[string]readMeasure{"at the base": small, "after the growth": large} {
					if unbounded := m.unbounded(); len(unbounded) != 0 || len(m.scans) == 0 {
						t.Errorf("%s, the %s form's plan %s reads %v through no Index Cond, of its scans %v; want every scan of pod_resumes and pod_releases through one",
							schema.name, form.name, size, unbounded, m.scans)
					}
				}
			}
		})
	}
}

// Each form of podResumesWithoutAFirstTurn answers the same rows on one database before
// 20261205224500 and after Migrate applies it there, the stuck form through StuckPodResumes and the
// unfinished form through UnfinishedPodResumesTx, each at the bound the daemon gives it: both
// times, each answers the ids the case table says it keeps, and the migration adds an index and
// changes no row. The negative control is in the table: each case a form leaves out is a resume
// that form would answer had it lost the condition the case is for, and the store before the
// migration answers as the daemon answers today.
func TestTheStuckAndStrandedReadsAnswerTheSameAcross20261205224500(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, podReleasesIssueSuspendingVersion-1)
	now := time.Now().UTC().Truncate(time.Microsecond)
	unfinishedBound, stuckBound := now, now.Add(-10*time.Minute)
	woke := now.Add(-time.Hour)

	var ended int64
	if err := st.Pool().QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
		values ('LEGION', $1, 'operator', 'a pause its held resumes waited out', $2, 'operator', '') returning id`,
		woke.Add(-time.Hour), woke.Add(-30*time.Minute)).Scan(&ended); err != nil {
		t.Fatalf("record the ended pause: %v", err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason)
		values ('PAUSED', $1, 'operator', 'a pause that holds its project now')`, woke.Add(-time.Hour)); err != nil {
		t.Fatalf("record the open pause: %v", err)
	}
	for _, release := range []struct {
		id                    int64
		project, issue, roles string
	}{
		{101, "legion", "LEGION-1", "implementer"},
		{102, "legion", "LEGION-1", "implementer"},
		{201, "legion", "LEGION-2", "implementer"},
		{202, "legion", "LEGION-2", ""},
		{301, "legion", "LEGION-3", "implementer"},
		{401, "legion", "LEGION-4", "implementer"},
		{402, "legion", "LEGION-4", "tester"},
		{901, "paused", "PAUSED-1", "implementer"},
	} {
		if _, err := st.Pool().Exec(ctx, `insert into pod_releases (id, project, issue, generation, roles, at) values ($1, $2, $3, 1, $4, $5)`,
			release.id, release.project, release.issue, release.roles, woke.Add(-2*time.Hour)); err != nil {
			t.Fatalf("record release %d: %v", release.id, err)
		}
	}

	// Each case is a resume, and keptUnfinished and keptStuck are whether the stranded read and
	// the stuck read keep it.
	cases := []struct {
		name                      string
		project, issue, role      string
		release, seen             int64
		held                      bool
		closed, firstTurn         bool
		queued, late, stuck       bool
		keptUnfinished, keptStuck bool
		id                        int64
	}{
		{name: "a resume of its issue's newest release", project: "legion", issue: "LEGION-1", role: "implementer",
			release: 102, seen: 102, keptUnfinished: true, keptStuck: true},
		{name: "a resume of an older release of its issue", project: "legion", issue: "LEGION-1", role: "tester",
			release: 101, seen: 102, keptUnfinished: false, keptStuck: true},
		{name: "a resume whose issue's newest release, after its own, suspended no role", project: "legion", issue: "LEGION-2", role: "implementer",
			release: 201, seen: 202, keptUnfinished: true, keptStuck: true},
		{name: "a resume a pause held, with no later release that suspended a role", project: "legion", issue: "LEGION-3", role: "implementer",
			held: true, seen: 301, keptUnfinished: true, keptStuck: true},
		{name: "a resume a pause held, with a later release that suspended a role", project: "legion", issue: "LEGION-4", role: "implementer",
			held: true, seen: 401, keptUnfinished: false, keptStuck: true},
		{name: "a closed resume", project: "legion", issue: "LEGION-1", role: "reviewer",
			release: 102, seen: 102, closed: true},
		{name: "a resume with a first turn", project: "legion", issue: "LEGION-1", role: "planner",
			release: 102, seen: 102, firstTurn: true},
		{name: "a queued resume", project: "legion", issue: "LEGION-1", role: "merger",
			release: 102, seen: 102, queued: true},
		{name: "a resume of a project paused now", project: "paused", issue: "PAUSED-1", role: "implementer",
			release: 901, seen: 901},
		{name: "a resume whose clock started after the bound", project: "legion", issue: "LEGION-1", role: "architect",
			release: 102, seen: 102, late: true},
		{name: "a resume marked stuck", project: "legion", issue: "LEGION-1", role: "designer",
			release: 102, seen: 102, stuck: true, keptUnfinished: true, keptStuck: false},
	}
	for i := range cases {
		c := &cases[i]
		var pause, closedAt, firstTurnAt any
		if c.held {
			pause = ended
		}
		if c.closed {
			closedAt = woke.Add(time.Minute)
		}
		if c.firstTurn {
			firstTurnAt = woke.Add(time.Minute)
		}
		clock := woke
		if c.late {
			clock = now.Add(time.Minute)
		}
		if err := st.Pool().QueryRow(ctx, `insert into pod_resumes (release_id, project, issue, role, kind, at, clock_at, seen_release,
				pause_id, closed_at, first_turn_at, queued, stuck)
			values ($1, $2, $3, $4, 'delivery', $5, $6, $7, $8, $9, $10, $11, $12) returning id`,
			c.release, c.project, c.issue, c.role, woke, clock, c.seen, pause, closedAt, firstTurnAt, c.queued, c.stuck).Scan(&c.id); err != nil {
			t.Fatalf("record %s: %v", c.name, err)
		}
	}
	var wantUnfinished, wantStuck []int64
	for _, c := range cases {
		if c.keptUnfinished {
			wantUnfinished = append(wantUnfinished, c.id)
		}
		if c.keptStuck {
			wantStuck = append(wantStuck, c.id)
		}
	}

	reads := func(when string) {
		t.Helper()
		var unfinished, stuck []int64
		for _, project := range []string{"legion", "paused"} {
			u, err := unfinishedResumes(ctx, st, project, unfinishedBound)
			if err != nil {
				t.Fatalf("%s, the stranded read of %s: %v", when, project, err)
			}
			s, err := st.StuckPodResumes(ctx, project, stuckBound)
			if err != nil {
				t.Fatalf("%s, the stuck read of %s: %v", when, project, err)
			}
			for _, r := range u {
				unfinished = append(unfinished, r.ID)
			}
			for _, r := range s {
				stuck = append(stuck, r.ID)
			}
		}
		slices.Sort(unfinished)
		slices.Sort(stuck)
		for _, form := range []struct {
			name      string
			got, want []int64
			keeps     func(int) bool
		}{
			{"the stranded read", unfinished, wantUnfinished, func(i int) bool { return cases[i].keptUnfinished }},
			{"the stuck read", stuck, wantStuck, func(i int) bool { return cases[i].keptStuck }},
		} {
			if reflect.DeepEqual(form.got, form.want) {
				continue
			}
			var wrong []string
			for i, c := range cases {
				if slices.Contains(form.got, c.id) != form.keeps(i) {
					wrong = append(wrong, fmt.Sprintf("%s (%d, kept %t)", c.name, c.id, form.keeps(i)))
				}
			}
			t.Errorf("%s, %s answers %v, want %v; the cases it answers otherwise than the table: %s",
				when, form.name, form.got, form.want, strings.Join(wrong, "; "))
		}
	}

	const index = `select indexdef from pg_indexes where tablename = 'pod_releases' and indexname = 'pod_releases_issue_suspending'`
	if got := rowsAsText(t, st, index); len(got) != 0 {
		t.Fatalf("pod_releases_issue_suspending before the migration = %v, want none", got)
	}
	reads("before the migration")
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if got := rowsAsText(t, st, index); len(got) != 1 || !strings.Contains(got[0], "USING btree (project, issue, id) WHERE (roles <> ''::text)") {
		t.Fatalf("pod_releases_issue_suspending after the migration = %v, want one btree index on (project, issue, id) where roles <> ''", got)
	}
	reads("after the migration")
}
