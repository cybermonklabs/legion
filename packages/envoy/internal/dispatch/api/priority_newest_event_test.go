// priority_newest_event_test.go holds the newest event under each priority, the part of the
// priorities read's one statement (priorityReadQuery) that reads it (priorityNewestEventCTE), to
// what it reads and to what it answers. It reads the event of last_seq of each member issue
// through the unique (issue_key, seq) of events, and no other event, and every read it makes is
// through an index. The walking statement's walk (priorityReadWalkQuery's priorityMemberWalk),
// main's with its step taken through the children term, reads issues once and no more shared
// buffers than main's walk. Its time is main's (mainPriorityNewestEventQuery) where no two writes
// of an issue overlap. Where a write of an issue began before another write of that issue
// committed, its time can be earlier, but by less than the time from that start to that commit.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const mainPriorityNewestEventQuery = `with recursive members_seed as (
		select ($1::text[])[i] as key, ($2::text[])[i] as priority
		from generate_subscripts($1::text[], 1) as seed(i)
	), ` + mainNewestEventWalk + `, members as (
		select distinct key, priority from members_spread
	)
	select m.priority, max(e.created_at)
	from members m
	join issues i on i.key = m.key
	join events e on e.issue_key = i.key
	where (cardinality($3::text[]) = 0 or i.project_key = any($3::text[]))
	group by m.priority`

const mainNewestEventWalk = `members_spread as (
		select s.key, s.priority, 0 as depth from members_seed s
		union all
		select c.key, m.priority, m.depth + 1
		from members_spread m join issues c on c.parent_key = m.key
		where m.depth < 32
	)`

const newestEventIndex = "events_issue_key_seq_key"

const (
	newestEventProject      = "NEWA"
	newestEventOtherProject = "NEWB"
)

const (
	newestEventSilentPriority   = "silent-work"
	newestEventUnstatedPriority = "nothing-stated"
)

const (
	newestEventBystanderRoots    = 40
	newestEventBystanderChildren = 24
)

type newestEventCorpus struct {
	served     *server
	database   *store.Store
	priorities []string
	trees      []string
}

func seedNewestEventCorpus(t *testing.T) newestEventCorpus {
	t.Helper()
	_, database, deps := newTestServer(t, testServerOptions{})
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	random := rand.New(rand.NewPCG(1, 2))
	eventsOf := func() int { return 30 + random.IntN(31) }

	numbers := map[string]int{}
	var issues, eventRows, nodes, tuples [][]any
	eventsFrom := base
	addIssue := func(parent *string, count int) string {
		project := newestEventProject
		if len(issues)%2 == 1 {
			project = newestEventOtherProject
		}
		numbers[project]++
		key := seededIssueKey(project, numbers[project])
		issues = append(issues, seededIssueRow{
			key: key, project: project, number: numbers[project], title: "Newest event work " + key,
			status: "todo", parent: parent, rank: seededRank(len(issues)), at: base, lastSeq: count,
		}.values())
		start := eventsFrom.Add(time.Duration(random.IntN(600)) * time.Minute)
		for seq := 1; seq <= count; seq++ {
			eventRows = append(eventRows, seededEvent(key, seq, "comment.created", `{}`, start.Add(time.Duration(seq)*time.Minute)))
		}
		return key
	}

	corpus := newestEventCorpus{served: directServer(deps), database: database}
	roots := map[int]string{}
	for depth := 1; depth <= 4; depth++ {
		priority := fmt.Sprintf("tree-depth-%d", depth)
		corpus.trees = append(corpus.trees, priority)
		root := addIssue(nil, eventsOf())
		roots[depth] = root
		tuples = append(tuples, seededAdvancesTuple(root, priority, base))
		level := []string{root}
		for range depth - 1 {
			var next []string
			for _, parent := range level {
				for range 2 {
					next = append(next, addIssue(&parent, eventsOf()))
				}
			}
			level = next
		}
	}
	addIssue(new(roots[3]), 0)
	shared := addIssue(new(roots[2]), eventsOf())
	tuples = append(tuples, seededAdvancesTuple(shared, corpus.trees[3], base))
	tuples = append(tuples, seededAdvancesTuple(roots[3], corpus.trees[0], base), seededAdvancesTuple(roots[3], corpus.trees[1], base))
	tuples = append(tuples, seededAdvancesTuple(addIssue(nil, 0), newestEventSilentPriority, base))
	eventsFrom = base.Add(24 * time.Hour)
	for range newestEventBystanderRoots {
		root := addIssue(nil, 1+random.IntN(5))
		for range newestEventBystanderChildren {
			addIssue(&root, 1+random.IntN(5))
		}
	}

	corpus.priorities = append(slices.Clone(corpus.trees), newestEventSilentPriority, newestEventUnstatedPriority)
	for index, id := range corpus.priorities {
		nodes = append(nodes, seededPriorityNode(t, id, "Priority "+id, "Work the newest event is read under.",
			"alice", fmt.Sprintf("s%02d", index), base))
	}
	copySeededRows(t, database, "projects", seededProjectColumns, [][]any{
		seededProject(newestEventProject, numbers[newestEventProject], base),
		seededProject(newestEventOtherProject, numbers[newestEventOtherProject], base),
	})
	copySeededRows(t, database, "issues", seededIssueColumns, issues)
	copySeededRows(t, database, "events", seededEventColumns, eventRows)
	copySeededRows(t, database, "priority_nodes", seededNodeColumns, nodes)
	copySeededRows(t, database, "priority_tuples", seededTupleColumns, tuples)
	return corpus
}

func priorityCorpusSeed(t *testing.T, database *store.Store, priorities []string) (keys, ids []string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`with recursive `+priorityMemberTerms+` select key, priority from members_seed order by key, priority`, priorities)
	if err != nil {
		t.Fatalf("read the relations of the corpus's priorities: %v", err)
	}
	defer rows.Close()
	keys, ids = []string{}, []string{}
	for rows.Next() {
		var key, id string
		if err := rows.Scan(&key, &id); err != nil {
			t.Fatalf("read a relation of the corpus's priorities: %v", err)
		}
		keys, ids = append(keys, key), append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the relations of the corpus's priorities: %v", err)
	}
	return keys, ids
}

var newestEventScopes = []struct {
	name     string
	projects []string
}{
	{"every project", []string{}},
	{"project " + newestEventProject, []string{newestEventProject}},
}

func newestEventTimes(t *testing.T, database *store.Store, statement string, seedKeys, seedIDs, projects []string) map[string]time.Time {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, seedKeys, seedIDs, projects)
	if err != nil {
		t.Fatalf("run the newest event statement: %v", err)
	}
	defer rows.Close()
	times := map[string]time.Time{}
	for rows.Next() {
		var id string
		var newest *time.Time
		if err := rows.Scan(&id, &newest); err != nil {
			t.Fatalf("read a row of the newest event statement: %v", err)
		}
		if newest == nil {
			t.Fatalf("the newest event statement answers %s with no time", id)
		}
		if _, twice := times[id]; twice {
			t.Fatalf("the newest event statement answers %s twice", id)
		}
		times[id] = *newest
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows of the newest event statement: %v", err)
	}
	return times
}

func priorityReadNewestEvents(t *testing.T, database *store.Store, statement string, priorities, projects []string) map[string]time.Time {
	t.Helper()
	var answer priorityReadAnswer
	if err := database.Pool.QueryRow(context.Background(), statement, priorities, projects).Scan(answer.targets()...); err != nil {
		t.Fatalf("run the priorities read's statement: %v", err)
	}
	times := map[string]time.Time{}
	for _, newest := range answer.newest {
		if newest.At == nil {
			t.Fatalf("the priorities read's statement answers %s with no time", newest.Priority)
		}
		if _, twice := times[newest.Priority]; twice {
			t.Fatalf("the priorities read's statement answers %s twice", newest.Priority)
		}
		times[newest.Priority] = *newest.At
	}
	return times
}

// TestPriorityNewestEventAnswersMainsTime holds the newest event under each priority to main's
// time where no two writes of an issue overlap. Over the corpus of seedNewestEventCorpus, whose
// events rise in time with their seq, the priorities read's statement (priorityReadQuery), which
// reads the member issues from priority_members as the corpus's writes left it through its
// triggers, answers main's (priority, time) rows, read with no project named and with one. The
// read that the route answers from (readPriorities), which walks the issues on this store since
// no fill of priority_members has run on it, carries main's time on each priority, and null where
// main answers none: a priority whose members have no event, or none in the project named.
func TestPriorityNewestEventAnswersMainsTime(t *testing.T) {
	t.Parallel()
	corpus := seedNewestEventCorpus(t)
	seedKeys, seedIDs := priorityCorpusSeed(t, corpus.database, corpus.priorities)
	answered := make([]map[string]time.Time, 0, len(newestEventScopes))
	for _, scope := range newestEventScopes {
		want := newestEventTimes(t, corpus.database, mainPriorityNewestEventQuery, seedKeys, seedIDs, scope.projects)
		for _, id := range []string{newestEventSilentPriority, newestEventUnstatedPriority} {
			if at, has := want[id]; has {
				t.Fatalf("main answers %v for %s over %s, which has no member with an event", at, id, scope.name)
			}
		}
		for _, id := range corpus.trees {
			if _, has := want[id]; !has && len(scope.projects) == 0 {
				t.Fatalf("main answers no time for %s over %s, so the comparison holds nothing of it", id, scope.name)
			}
		}
		answered = append(answered, want)

		got := priorityReadNewestEvents(t, corpus.database, priorityReadQuery, corpus.priorities, scope.projects)
		if !maps.EqualFunc(got, want, time.Time.Equal) {
			t.Errorf("the newest event over %s answers\n%v\nwant main's\n%v", scope.name, got, want)
		}

		body, _, err := corpus.served.readPriorities(context.Background(), scope.projects, false)
		if err != nil {
			t.Fatalf("read the priorities over %s: %v", scope.name, err)
		}
		if ids := priorityIDsOf(body); !slices.Equal(ids, corpus.priorities) {
			t.Fatalf("the read over %s answers the priorities %v, want %v", scope.name, ids, corpus.priorities)
		}
		for _, row := range body.Priorities {
			wantAt, has := want[row.ID]
			switch newest := row.Work.NewestEventAt; {
			case !has && newest != nil:
				t.Errorf("the read over %s answers %v for %s, want null, as main answers no time for it", scope.name, *newest, row.ID)
			case has && newest == nil:
				t.Errorf("the read over %s answers null for %s, want main's %v", scope.name, row.ID, wantAt)
			case has && !newest.Equal(wantAt):
				t.Errorf("the read over %s answers %v for %s, want main's %v", scope.name, *newest, row.ID, wantAt)
			}
		}
	}
	if maps.EqualFunc(answered[0], answered[1], time.Time.Equal) {
		t.Fatalf("main answers the same times over %s and over %s, so the read with one project holds nothing the other does not:\n%v",
			newestEventScopes[0].name, newestEventScopes[1].name, answered[0])
	}
}

// TestPriorityNewestEventReadsOneEventOfEachMember holds the plans of the newest event under each
// priority to what they read. The plans are two, each run and measured at the planner's default
// settings, with no enable_* setting changed, which are the settings the server's connections
// plan under: the generic plan that a prepared statement settles on
// (explaintest.AnalyzedGenericPlan) and the plan made for the values of the read
// (explaintest.AnalyzedPlanUnder). Each is read with no project named and with one. Sequential
// scans stay on: with them off, the planner reads a table it would scan whole through the whole of
// one of its indexes instead, with no index condition, which is the same read under another name,
// in a plan the server does not run. The corpus is read in three states of each issue's
// newest-event pair (newestEventStates): as written, with every pair null, which is a deployment
// before 20261125144002 fills it; after that fill; and with one member issue's pair a seq behind
// its last_seq, as an append by the release before 20261125143901 leaves it during a roll or
// after a rollback. In each, the priorities read's statement (priorityReadQuery) answers main's
// times, and each of its plans:
//
//   - reads, in its newest event (newestEventRead), the event of last_seq of exactly the member
//     issues whose pair does not name it, and no other event (requireNewestEventProbes): every
//     member issue with an event before the fill, none after it, and the one whose pair is behind
//     in the third state. Each read is an Index Scan of events_issue_key_seq_key on both its
//     columns that answers at most one row;
//   - reads every table through an index in its newest event (requireKeyedBesideTheWalk), and
//     reads no issues row of a member issue at all: it takes each member issue's last_seq and
//     newest-event pair from priority_members (20261206010100), so it holds no member_issue
//     (requireNoMemberIssueRead). The rule the walking statement's member_issue is held to, one
//     scan of issues that runs once (requireMemberIssueReadsIssuesOnce), is the bound against
//     probing issues_pkey once for each member issue, which a statement that reads none keeps.
//
// The statement holds no walk: it reads the member issues from priority_members. The walk of the
// walking statement (priorityReadWalkQuery) is held on the corpus of production's counts
// (TestThePrioritiesReadWalksIssuesOnceOnTheCorpus), where it walks as a deployment's does; on this
// corpus the planner sizes it from the few relations it holds and reads the children term at each
// step. The newest event alone with its walk keyed through issues_parent_key
// (priorityNewestEventKeyedWalkQuery) is held to one event of each member issue
// (requireOneEventOfEachMember) and to an index condition on every scan (requireEveryScanKeyed).
//
// Each check must fail a control under each plan over each scope, and the test fails when one
// passes, since the check would then be one that cannot fail (explaintest.RequireControlFails):
//
//   - main's text fails the read of events and the reads beside the walk: it joins every event of
//     every member issue, and its plans read events in a Seq Scan and the members' issues rows
//     with no index condition, in a Seq Scan or a whole Index Only Scan of issues_pkey;
//   - a copy of the walking statement whose member_issue probes issues_pkey for each member issue
//     (priorityMemberIssueProbedQuery) fails the one read of issues in member_issue.
//
// The control of the index condition on every scan, the statement's walk, which reads issues in a
// Seq Scan, is held on the corpus of production's counts with the walk holds
// (TestThePrioritiesReadWalksIssuesOnceOnTheCorpus).
func TestPriorityNewestEventReadsOneEventOfEachMember(t *testing.T) {
	t.Parallel()
	corpus := seedNewestEventCorpus(t)
	settleSpeedCorpus(t, corpus.database)
	seedKeys, seedIDs := priorityCorpusSeed(t, corpus.database, corpus.priorities)
	ctx := context.Background()
	keys := explaintest.NewIndexKeys(corpus.database.Pool)
	connection, err := corpus.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the generic plans: %v", err)
	}
	defer connection.Release()

	const mains, statement, keyed, probed = 0, 1, 2, 3
	for stateNumber, state := range newestEventStates {
		if state.setup != nil {
			state.setup(t, corpus.database)
		}
		for scopeNumber, scope := range newestEventScopes {
			members := newestEventMemberIssues(t, corpus.database, corpus.priorities, scope.projects, scope.name)
			over := scope.name + " " + state.name
			if got, want := priorityReadNewestEvents(t, corpus.database, priorityReadQuery, corpus.priorities, scope.projects),
				newestEventTimes(t, corpus.database, mainPriorityNewestEventQuery, seedKeys, seedIDs, scope.projects); !maps.EqualFunc(got, want, time.Time.Equal) {
				t.Errorf("the newest event over %s answers\n%v\nwant main's\n%v", over, got, want)
			}
			seeded := []any{seedKeys, seedIDs, scope.projects}
			texts := []struct {
				name, statement string
				arguments       []any
			}{
				mains:     {"main's newest event", mainPriorityNewestEventQuery, seeded},
				statement: {"the priorities read's statement", priorityReadQuery, []any{corpus.priorities, scope.projects}},
				keyed:     {"the newest event with its walk keyed", priorityNewestEventKeyedWalkQuery, seeded},
				probed:    {"the walking statement with member_issue probed", priorityMemberIssueProbedQuery(t), []any{corpus.priorities, scope.projects}},
			}
			plans := []struct {
				name  string
				plans []json.RawMessage
			}{{name: "the generic plan"}, {name: "the plan for its values"}}
			for textNumber, text := range texts {
				parameters, literals := benchtime.PreparedArguments(t, text.name+" over "+over, text.arguments...)
				plans[0].plans = append(plans[0].plans, explaintest.AnalyzedGenericPlan(t, ctx, connection,
					fmt.Sprintf("newest_event_%d_%d_%d", stateNumber, scopeNumber, textNumber), text.statement, parameters, literals))
				plans[1].plans = append(plans[1].plans, explaintest.AnalyzedPlanUnder(t, ctx, corpus.database.Pool,
					text.statement, nil, text.arguments...))
			}
			for _, plan := range plans {
				subjects := make([]string, len(texts))
				for textNumber, text := range texts {
					subjects[textNumber] = fmt.Sprintf("%s under %s over %s", text.name, plan.name, over)
				}
				requireNewestEventProbes(t, keys, plan.plans[statement], subjects[statement], state.probes(members))
				requireKeyedBesideTheWalk(t, newestEventRead, plan.plans[statement], subjects[statement])
				requireNoMemberIssueRead(t, plan.plans[statement], subjects[statement])
				requireOneEventOfEachMember(t, keys, newestEventRead, plan.plans[keyed], subjects[keyed], members.issues)
				requireEveryScanKeyed(t, plan.plans[keyed], subjects[keyed])

				for _, control := range []struct {
					text       int
					cannotTell string
					check      func(t testing.TB, plan json.RawMessage, subject string)
				}{
					{mains, "a read of every event from one read of a member", func(t testing.TB, plan json.RawMessage, subject string) {
						requireOneEventOfEachMember(t, keys, mainsNewestEventRead, plan, subject, members.issues)
					}},
					{mains, "a read of a whole table beside the walk from a read through an index", func(t testing.TB, plan json.RawMessage, subject string) {
						requireKeyedBesideTheWalk(t, mainsNewestEventRead, plan, subject)
					}},
					{probed, "a member_issue that probes issues_pkey once for each member issue from one that reads issues in one scan", requireMemberIssueReadsIssuesOnce},
				} {
					subject, controlPlan := subjects[control.text], plan.plans[control.text]
					explaintest.RequireControlFails(t, subject, "a control", control.cannotTell, controlPlan,
						func(t testing.TB) { control.check(t, controlPlan, subject) })
				}
			}
		}
	}
}

var newestEventStates = []struct {
	name   string
	setup  func(t *testing.T, database *store.Store)
	probes func(members newestEventMembers) int
}{
	{"before the fill", nil, func(members newestEventMembers) int { return members.withEvents }},
	{"after the fill", fillNewestEventPairs, func(newestEventMembers) int { return 0 }},
	{"with one pair behind its last_seq", func(t *testing.T, database *store.Store) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), `update issues set last_event_at_seq = last_seq - 1
			where key = (
				select i.key from issues i
				where i.project_key = '`+newestEventProject+`' and i.last_seq > 0
					and i.key in (select t.from_id from priority_tuples t)
				order by i.key collate "C" limit 1
			)`); err != nil {
			t.Fatalf("set one member issue's newest-event pair a seq behind its last_seq: %v", err)
		}
	}, func(newestEventMembers) int { return 1 }},
}

func requireNewestEventProbes(t testing.TB, keys *explaintest.IndexKeys, plan json.RawMessage, subject string, want int) {
	t.Helper()
	plan = newestEventRead(t, plan, subject)
	loops := newestEventProbeLoops(t, keys, plan, subject)
	t.Logf("%s reads events %v times in its newest event, want %d", subject, loops, want)
	if loops != float64(want) {
		t.Errorf("%s reads events %v times in its newest event, want %d, one for each member issue whose newest-event pair does not name its event of last_seq:\n%s",
			subject, loops, want, plan)
	}
}

var newestEventMembersQuery = `with recursive ` + priorityMemberTerms + `
	select
		(select count(*) from members m join issues i on i.key = m.key where ` + priorityProjectFilter + `),
		(select count(distinct m.key) from members m join issues i on i.key = m.key where ` + priorityProjectFilter + `),
		(select count(distinct m.key) from members m join issues i on i.key = m.key where i.last_seq > 0 and ` + priorityProjectFilter + `),
		(select count(*) from issues i where i.last_seq > 0 and ` + priorityProjectFilter + `)`

type newestEventMembers struct {
	issues, withEvents int
}

func newestEventMemberIssues(t *testing.T, database *store.Store, priorities, projects []string, scope string) newestEventMembers {
	t.Helper()
	var rows, members, withEvents, issues int
	if err := database.Pool.QueryRow(context.Background(), newestEventMembersQuery, priorities, projects).
		Scan(&rows, &members, &withEvents, &issues); err != nil {
		t.Fatalf("count the member issues over %s: %v", scope, err)
	}
	t.Logf("over %s the read joins %d member issues, %d of them with an event, in %d member rows, and %d issues with an event stand in its projects",
		scope, members, withEvents, rows, issues)
	if members >= rows {
		t.Fatalf("over %s the read joins %d member issues in %d member rows, so no issue advances two priorities and the check would pass a probe for each member row",
			scope, members, rows)
	}
	return newestEventMembers{issues: members, withEvents: withEvents}
}

func requireOneEventOfEachMember(t testing.TB, keys *explaintest.IndexKeys, read newestEventReadOf, plan json.RawMessage, subject string, members int) {
	t.Helper()
	plan = read(t, plan, subject)
	loops := newestEventProbeLoops(t, keys, plan, subject)
	if loops == 0 {
		t.Errorf("%s ran no read of events, so its plan shows nothing of how it reads them:\n%s", subject, plan)
	}
	t.Logf("%s reads events %v times in all, for the %d member issues it joins", subject, loops, members)
	if loops > float64(members) {
		t.Errorf("%s reads events %v times in all, more than the %d member issues it joins, want at most one read for each member issue:\n%s",
			subject, loops, members, plan)
	}
}

func newestEventProbeLoops(t testing.TB, keys *explaintest.IndexKeys, plan json.RawMessage, subject string) float64 {
	t.Helper()
	keys.RequireIndexKeyed(t, plan, newestEventIndex, subject, explaintest.CondRequired)
	var loops float64
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation != "events" {
			continue
		}
		loops += node.Loops
		if node.Type != "Index Scan" || node.Index != newestEventIndex {
			t.Errorf("%s reads events by %s, want only Index Scans of %s:\n%s", subject, node, newestEventIndex, plan)
			continue
		}
		if !explaintest.CondNamesFirstKey(node.IndexCond, "seq") {
			t.Errorf("%s reads %s on `%s`, which names no seq, so it reads every event of an issue, want its one event of last_seq:\n%s",
				subject, node, node.IndexCond, plan)
		}
		if node.Rows > 1 {
			t.Errorf("%s reads %v rows of events through %s each of the %v times it runs, want at most one:\n%s",
				subject, node.Rows, node, node.Loops, plan)
		}
	}
	return loops
}

func planSubplan(t testing.TB, plan json.RawMessage, name, subject string) json.RawMessage {
	t.Helper()
	subplans := planSubplans(t, plan, name, subject)
	if len(subplans) != 1 {
		t.Fatalf("%s holds %d plans of %s, want one:\n%s", subject, len(subplans), name, plan)
	}
	return subplans[0]
}

type newestEventReadOf func(t testing.TB, plan json.RawMessage, subject string) json.RawMessage

func newestEventRead(t testing.TB, plan json.RawMessage, subject string) json.RawMessage {
	t.Helper()
	return planSubplan(t, plan, priorityNewestEventCTE, subject)
}

func mainsNewestEventRead(t testing.TB, plan json.RawMessage, subject string) json.RawMessage {
	t.Helper()
	if reads := planSubplans(t, plan, priorityNewestEventCTE, subject); len(reads) > 0 {
		t.Fatalf("%s holds %d plans of %s, which main's text has none of:\n%s", subject, len(reads), priorityNewestEventCTE, plan)
	}
	return plan
}

func planSubplans(t testing.TB, plan json.RawMessage, name, subject string) []json.RawMessage {
	t.Helper()
	var found []json.RawMessage
	var visit func(node json.RawMessage)
	visit = func(node json.RawMessage) {
		var read struct {
			SubplanName string            `json:"Subplan Name"`
			Plans       []json.RawMessage `json:"Plans"`
		}
		if err := json.Unmarshal(node, &read); err != nil {
			t.Fatalf("decode a node of the plan of %s: %v", subject, err)
		}
		if read.SubplanName == name {
			found = append(found, node)
		}
		for _, child := range read.Plans {
			visit(child)
		}
	}
	visit(plan)
	return found
}

func requireKeyedBesideTheWalk(t testing.TB, read newestEventReadOf, plan json.RawMessage, subject string) {
	t.Helper()
	newest := read(t, plan, subject)
	unkeyed := explaintest.ScansWithoutIndexCond(t, newest)
	for _, walk := range planSubplans(t, newest, newestEventWalkCTE, subject) {
		for _, scan := range explaintest.ScansWithoutIndexCond(t, walk) {
			if at := slices.Index(unkeyed, scan); at >= 0 {
				unkeyed = slices.Delete(unkeyed, at, at+1)
			}
		}
	}
	if len(unkeyed) > 0 {
		t.Errorf("%s reads %s with no index condition in its newest event beside its walk over the members (%s), want every read beside the walk through an index:\n%s",
			subject, strings.Join(unkeyed, ", "), newestEventWalkCTE, plan)
	}
}

func requireMemberIssueReadsIssuesOnce(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	var reads []string
	loops := 0.0
	for _, scan := range explaintest.Scans(t, planSubplan(t, plan, priorityMemberIssueCTE, subject)) {
		if scan.Relation != "issues" {
			continue
		}
		through := "no index"
		if scan.Index != "" {
			through = scan.Index
		}
		reads = append(reads, fmt.Sprintf("a scan of issues through %s that runs %v times", through, scan.Loops))
		loops += scan.Loops
	}
	if len(reads) != 1 || loops != 1 {
		t.Errorf("%s reads issues in %s in %d scans, running %v times in all (%s), want one scan of issues that runs once:\n%s",
			subject, priorityMemberIssueCTE, len(reads), loops, strings.Join(reads, "; "), plan)
		return
	}
	t.Logf("%s reads issues in %s in one scan, %s", subject, priorityMemberIssueCTE, reads[0])
}

func requireNoMemberIssueRead(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	if reads := planSubplans(t, plan, priorityMemberIssueCTE, subject); len(reads) > 0 {
		t.Errorf("%s holds %d plans of %s, want none, since it takes each member issue's values from priority_members:\n%s",
			subject, len(reads), priorityMemberIssueCTE, plan)
	}
	for _, scan := range explaintest.Scans(t, newestEventRead(t, plan, subject)) {
		if scan.Relation != "" && scan.Relation != "events" {
			t.Errorf("%s reads %s in its newest event, want events alone:\n%s", subject, scan.Relation, plan)
		}
	}
}

func priorityMemberIssueProbedQuery(t testing.TB) string {
	t.Helper()
	joined := `from (select distinct key collate "C" as key from members) m
		join issues i on i.key = m.key
		where ` + priorityProjectFilter + `
	), member_event`
	probed := `from (select distinct key as key from members) m
		cross join lateral (select * from issues i where i.key = m.key offset 0) i
		where ` + priorityProjectFilter + `
	), member_event`
	if strings.Count(priorityReadWalkQuery, joined) != 1 {
		t.Fatalf("the priorities read's walking statement does not read member_issue as one join of members to issues, so the control that probes issues for each member issue copies no text the read runs:\n%s", priorityReadWalkQuery)
	}
	return strings.Replace(priorityReadWalkQuery, joined, probed, 1)
}

func requireEveryScanKeyed(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
		t.Errorf("%s reads %s with no index condition, want every read through an index, the walk's over the members included:\n%s",
			subject, strings.Join(unkeyed, ", "), plan)
	}
}

// TestPriorityNewestEventIsEarlierOnlyInsideItsBound holds the newest event under each priority,
// where two writes of an issue overlap, to a time earlier than main's by less than the time from
// the start of the write that began first to the other write's commit. Each write is an append
// through the broker (events.Broker.Append) on a transaction of the test's own pool, as Dispatch
// appends an event. In each case, the transaction that began first commits last, so its event is
// the issue's event of last_seq, and its created_at, its own start, is earlier than the other
// write's. The newest event is then that earlier time, main's is the later one, and the two stand
// apart by less than the time from the first write's start to the other write's commit. The
// commit is read as the server's clock_timestamp() once the commit has returned, which is after
// the commit.
//
// Each case holds a priority of its own, whose members no other case writes to. The cases run one
// after another, since the second counts the backends of the test's database that wait on a lock.
func TestPriorityNewestEventIsEarlierOnlyInsideItsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	at := time.Now().UTC().Add(-time.Hour)
	const project = "OVER"
	one, waits, twoRoot, twoChild := seededIssueKey(project, 1), seededIssueKey(project, 2),
		seededIssueKey(project, 3), seededIssueKey(project, 4)
	issues := [][]any{}
	for number, key := range []string{one, waits, twoRoot, twoChild} {
		row := seededIssueRow{
			key: key, project: project, number: number + 1, title: "Overlapping writes " + key,
			status: "todo", rank: seededRank(number), at: at,
		}
		if key == twoChild {
			row.parent = new(twoRoot)
		}
		issues = append(issues, row.values())
	}
	copySeededRows(t, database, "projects", seededProjectColumns, [][]any{seededProject(project, len(issues), at)})
	copySeededRows(t, database, "issues", seededIssueColumns, issues)
	seedKeys := []string{one, waits, twoRoot}
	seedIDs := []string{"overlap-one", "overlap-waits", "overlap-two-members"}
	nodes, tuples := [][]any{}, [][]any{}
	for index, id := range seedIDs {
		nodes = append(nodes, seededPriorityNode(t, id, "Priority "+id, "Work written in overlapping writes.",
			"alice", fmt.Sprintf("o%02d", index), at))
		tuples = append(tuples, seededAdvancesTuple(seedKeys[index], id, at))
	}
	copySeededRows(t, database, "priority_nodes", seededNodeColumns, nodes)
	copySeededRows(t, database, "priority_tuples", seededTupleColumns, tuples)

	t.Run("A begins, B appends and commits, then A appends", func(t *testing.T) {
		a := beginOverlapWrite(t, database)
		b := beginOverlapWrite(t, database)
		later := b.append(t, broker, one)
		b.commit(t)
		committed := serverClock(t, database)
		earlier := a.append(t, broker, one)
		a.commit(t)
		requireOverlap(t, a, earlier, later)
		requireNewestInsideBound(t, database, seedKeys, seedIDs, "overlap-one", earlier.CreatedAt, later.CreatedAt,
			committed.Sub(a.began))
	})

	t.Run("A begins, B appends, A's append waits on the issue's lock until B commits", func(t *testing.T) {
		ctx := t.Context()
		a := beginOverlapWrite(t, database)
		b := beginOverlapWrite(t, database)
		later := b.append(t, broker, waits)
		type appended struct {
			event model.Event
			err   error
		}
		waited, done := make(chan appended, 1), make(chan struct{})
		go func() {
			defer close(done)
			event, err := broker.Append(ctx, a.tx, overlapEvent(waits))
			waited <- appended{event, err}
		}()
		testcleanup.Add(t, func() {
			_ = b.tx.Rollback(context.Background())
			<-done
		})
		awaitLockWaiters(t, database, 1)
		b.commit(t)
		committed := serverClock(t, database)
		result := testwait.Receive(t, "A's append once B committed", waited)
		if result.err != nil {
			t.Fatalf("append A's event once B committed: %v", result.err)
		}
		earlier := result.event
		a.commit(t)
		requireOverlap(t, a, earlier, later)
		requireNewestInsideBound(t, database, seedKeys, seedIDs, "overlap-waits", earlier.CreatedAt, later.CreatedAt,
			committed.Sub(a.began))
	})

	t.Run("two members, each with an overlap of its own length", func(t *testing.T) {
		childA := beginOverlapWrite(t, database)

		rootA := beginOverlapWrite(t, database)
		rootB := beginOverlapWrite(t, database)
		rootLater := rootB.append(t, broker, twoRoot)
		rootB.commit(t)
		rootCommitted := serverClock(t, database)
		rootEarlier := rootA.append(t, broker, twoRoot)
		rootA.commit(t)
		requireOverlap(t, rootA, rootEarlier, rootLater)

		childB := beginOverlapWrite(t, database)
		childLater := childB.append(t, broker, twoChild)
		childB.commit(t)
		childCommitted := serverClock(t, database)
		childEarlier := childA.append(t, broker, twoChild)
		childA.commit(t)
		requireOverlap(t, childA, childEarlier, childLater)

		shorter, longer := rootCommitted.Sub(rootA.began), childCommitted.Sub(childA.began)
		if longer <= shorter {
			t.Fatalf("the child's overlap is %v and the root's %v, want the child's the longer, so the case is not the one it names", longer, shorter)
		}
		if apart := childLater.CreatedAt.Sub(rootEarlier.CreatedAt); apart <= shorter {
			t.Fatalf("the two times stand %v apart, within the shorter overlap of %v, so the case does not tell the two overlaps apart", apart, shorter)
		}
		requireNewestInsideBound(t, database, seedKeys, seedIDs, "overlap-two-members", rootEarlier.CreatedAt,
			childLater.CreatedAt, longer)
	})
}

type overlapWrite struct {
	tx    pgx.Tx
	began time.Time
}

func beginOverlapWrite(t *testing.T, database *store.Store) overlapWrite {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a write: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	var began time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
		t.Fatalf("read the write's start: %v", err)
	}
	return overlapWrite{tx: tx, began: began}
}

func overlapEvent(key string) model.Event {
	return model.Event{
		IssueKey: new(key),
		Type:     "test.overlap",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload:  map[string]any{},
	}
}

func (w overlapWrite) append(t *testing.T, broker *events.Broker, key string) model.Event {
	t.Helper()
	appended, err := broker.Append(t.Context(), w.tx, overlapEvent(key))
	if err != nil {
		t.Fatalf("append an event on %s: %v", key, err)
	}
	return appended
}

func (w overlapWrite) commit(t *testing.T) {
	t.Helper()
	if err := w.tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit a write: %v", err)
	}
}

func serverClock(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the server's clock: %v", err)
	}
	return now
}

func requireOverlap(t *testing.T, first overlapWrite, earlier, later model.Event) {
	t.Helper()
	if !earlier.CreatedAt.Equal(first.began) {
		t.Fatalf("the event of the write that began first was created at %v, want its transaction's start %v", earlier.CreatedAt, first.began)
	}
	if !earlier.CreatedAt.Before(later.CreatedAt) {
		t.Fatalf("the write that began first was created at %v, not before the other write's %v", earlier.CreatedAt, later.CreatedAt)
	}
	if earlier.Seq != later.Seq+1 {
		t.Fatalf("the write that began first took seq %d, want %d, the one after the other write's", earlier.Seq, later.Seq+1)
	}
}

func requireNewestInsideBound(t *testing.T, database *store.Store, seedKeys, seedIDs []string, priority string, wantNew, wantMain time.Time, bound time.Duration) {
	t.Helper()
	newest, has := priorityReadNewestEvents(t, database, priorityReadQuery, seedIDs, []string{})[priority]
	if !has {
		t.Fatalf("the newest event answers no time for %s", priority)
	}
	mains, has := newestEventTimes(t, database, mainPriorityNewestEventQuery, seedKeys, seedIDs, []string{})[priority]
	if !has {
		t.Fatalf("main answers no time for %s", priority)
	}
	if !newest.Equal(wantNew) {
		t.Errorf("the newest event under %s is %v, want %v, the created_at of the write that began first and committed last, whose event is of last_seq",
			priority, newest, wantNew)
	}
	if !mains.Equal(wantMain) {
		t.Errorf("main's newest event under %s is %v, want %v, the created_at of the write that began last", priority, mains, wantMain)
	}
	if newest.After(mains) {
		t.Errorf("the newest event under %s is %v, later than main's %v", priority, newest, mains)
	}
	if apart := mains.Sub(newest); apart >= bound {
		t.Errorf("main's newest event under %s is %v later than the newest event, want less than the %v from the first write's start to the other write's commit",
			priority, apart, bound)
	}
}
