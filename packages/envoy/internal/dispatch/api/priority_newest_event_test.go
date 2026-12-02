// These tests compare the projection's newest event to the original read of the largest
// event timestamp. The two are equal when appends do not overlap; when they do, the event of
// the last sequence can precede the largest time, but only inside the overlap's bound.
package api

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// mainPriorityNewestEventQuery freezes the timestamp oracle at cdb2baa0. It reads the greatest
// event timestamp of the members, rather than the timestamp of each member's final sequence.
// It takes the seed and projects as arguments and does not read the projection.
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

// mainNewestEventWalk descends from stated relations, as the timestamp oracle did.
const mainNewestEventWalk = `members_spread as (
		select s.key, s.priority, 0 as depth from members_seed s
		union all
		select c.key, m.priority, m.depth + 1
		from members_spread m join issues c on c.parent_key = m.key
		where m.depth < 32
	)`

// newestEventIndex is the unique (issue_key, seq) index. The projection read does not probe it.
const newestEventIndex = "events_issue_key_seq_key"

// The two projects of the corpus the newest event is read over (seedNewestEventCorpus). The read
// with one project names the first, and leaves out the issues of the second.
const (
	newestEventProject      = "NEWA"
	newestEventOtherProject = "NEWB"
)

// The priorities of the corpus that no time is read for: one stated on an issue that has no
// event, and one that no issue states.
const (
	newestEventSilentPriority   = "silent-work"
	newestEventUnstatedPriority = "nothing-stated"
)

// The bystander trees hold later events but no priority relations, so they affect no answer.
const (
	newestEventBystanderRoots    = 40
	newestEventBystanderChildren = 24
)

// newestEventCorpus is what seedNewestEventCorpus wrote: the server that reads it, its store, the
// priorities it holds in rank order, and of those the four stated on the trees.
type newestEventCorpus struct {
	served     *server
	database   *store.Store
	priorities []string
	trees      []string
}

// seedNewestEventCorpus writes the fixtures for the timestamp comparison in bulk. For each
// depth from 1 to 4 it states a priority on a root and gives each issue above the last level two children.
// The issues go to the two projects in turn. Each issue holds 30 to 60 events whose seq and time
// rise together, one minute apart from a start of its own, as appends that each commit before
// the next begins write them. So the event of last_seq of each issue is its newest, and the
// newest event of a priority is on the member whose events go on longest. Beside the trees:
//
//   - the depth-3 tree holds one more child of its root, with no event, among members that have
//     events;
//   - one more child of the depth-2 tree's root also states the depth-4 priority, so one issue
//     advances two priorities;
//   - the depth-3 tree's root also states the depth-1 and the depth-2 priorities, so each issue
//     of that tree, in both projects, advances three;
//   - newestEventSilentPriority is stated on one issue of its own, which has no event;
//   - newestEventUnstatedPriority is stated on no issue;
//   - the issues of newestEventBystanderRoots trees advance no priority. Each holds 1 to 5
//     events, which begin a day after the start of the members' events and so are later than all
//     of them.
//
// The random source has a fixed seed, so every run writes the same rows.
func seedNewestEventCorpus(t *testing.T) newestEventCorpus {
	t.Helper()
	_, database, deps := newTestServer(t, testServerOptions{})
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	random := rand.New(rand.NewPCG(1, 2))
	eventsOf := func() int { return 30 + random.IntN(31) }

	numbers := map[string]int{}
	var issues, eventRows, nodes, tuples [][]any
	// eventsFrom is the earliest start of the events of the next issue that addIssue writes.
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

// priorityCorpusSeed reads the current asserted relations of the specified priorities from the
// tuple log for the timestamp oracle, independent of the projection.
func priorityCorpusSeed(t *testing.T, database *store.Store, priorities []string) (keys, ids []string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select from_id, to_id from (`+
			prioritystore.AdvancesTupleRead(", t.asserted", "and t.to_id = any($1::text[])")+
			`) newest where asserted order by from_id, to_id`, priorities)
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

// newestEventScopes are the two reads each test makes: with no project named, as the page reads
// it, and with one project named.
var newestEventScopes = []struct {
	name     string
	projects []string
}{
	{"every project", []string{}},
	{"project " + newestEventProject, []string{newestEventProject}},
}

// newestEventTimes runs the timestamp oracle over the seed and returns its times by priority.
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

// priorityReadNewestEvents runs the priorities read's statement (priorityReadQuery) over the
// live priorities and the projects of a read, and answers the time of each priority by its id, as
// the statement's column of the newest events answers it.
func priorityReadNewestEvents(t *testing.T, database *store.Store, priorities, projects []string) map[string]time.Time {
	t.Helper()
	var answer priorityReadAnswer
	if err := database.Pool.QueryRow(context.Background(), priorityReadQuery, priorities, projects).Scan(answer.targets()...); err != nil {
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
// events rise in time with their seq, the priorities read's statement (priorityReadQuery) answers
// main's (priority, time) rows, read with no project named and with one. The read that the route
// answers from (readPriorities) carries main's time on each priority, and null where main answers
// none: a priority whose members have no event, or none in the project named.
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

		got := priorityReadNewestEvents(t, corpus.database, corpus.priorities, scope.projects)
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
	// The three priorities: each is stated on one issue, and the third on the root whose child is
	// its second member. Main's text takes their relations as the seed's two arrays; the read's
	// statement reads them from the store.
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
		// B's end lets A's append through, and A's append ends before the cleanups roll A
		// back, so the two never use A's connection at once.
		t.Cleanup(func() {
			_ = b.tx.Rollback(context.Background())
			<-done
		})
		awaitLockWaiters(t, database, 1)
		b.commit(t)
		committed := serverClock(t, database)
		var earlier model.Event
		select {
		case result := <-waited:
			if result.err != nil {
				t.Fatalf("append A's event once B committed: %v", result.err)
			}
			earlier = result.event
		case <-time.After(15 * time.Second):
			t.Fatal("A's append still waits 15 s after B committed")
		}
		a.commit(t)
		requireOverlap(t, a, earlier, later)
		requireNewestInsideBound(t, database, seedKeys, seedIDs, "overlap-waits", earlier.CreatedAt, later.CreatedAt,
			committed.Sub(a.began))
	})

	t.Run("two members, each with an overlap of its own length", func(t *testing.T) {
		// The child's overlap holds the root's whole overlap inside it, so it is the longer.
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
		// The newest event is the root's earlier write, which began after the child's, and
		// main's is the child's later write, which began after every other. The two stand
		// further apart than the root's overlap, so only the longer overlap bounds them.
		if apart := childLater.CreatedAt.Sub(rootEarlier.CreatedAt); apart <= shorter {
			t.Fatalf("the two times stand %v apart, within the shorter overlap of %v, so the case does not tell the two overlaps apart", apart, shorter)
		}
		requireNewestInsideBound(t, database, seedKeys, seedIDs, "overlap-two-members", rootEarlier.CreatedAt,
			childLater.CreatedAt, longer)
	})
}

// overlapWrite is one writing transaction of an overlap: the transaction, and its start, now(),
// which is the created_at of every event it appends (store/migrations/0001_init.up.sql).
type overlapWrite struct {
	tx    pgx.Tx
	began time.Time
}

// beginOverlapWrite begins a transaction on database's pool and reads its start. A transaction
// that the test does not commit rolls back when the test ends.
func beginOverlapWrite(t *testing.T, database *store.Store) overlapWrite {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a write: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	var began time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
		t.Fatalf("read the write's start: %v", err)
	}
	return overlapWrite{tx: tx, began: began}
}

// overlapEvent is the event each write appends on the issue key.
func overlapEvent(key string) model.Event {
	return model.Event{
		IssueKey: new(key),
		Type:     "test.overlap",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload:  map[string]any{},
	}
}

// append appends overlapEvent on key in w's transaction, through broker.
func (w overlapWrite) append(t *testing.T, broker *events.Broker, key string) model.Event {
	t.Helper()
	appended, err := broker.Append(t.Context(), w.tx, overlapEvent(key))
	if err != nil {
		t.Fatalf("append an event on %s: %v", key, err)
	}
	return appended
}

// commit commits w's transaction.
func (w overlapWrite) commit(t *testing.T) {
	t.Helper()
	if err := w.tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit a write: %v", err)
	}
}

// serverClock is the server's clock now, clock_timestamp(), the clock that now() reads a
// transaction's start from.
func serverClock(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the server's clock: %v", err)
	}
	return now
}

// requireOverlap holds one overlap to the case it names, before any time is read. The earlier
// event, which first wrote, carries first's start as its created_at, and that is before the later
// event's. It took the issue's next seq after the later event, since the issue's lock let first
// take its seq only after the other write committed.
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

// requireNewestInsideBound holds priority's two times to that bound after an overlap. The newest
// event, which the read's statement answers over the live priorities seedIDs, is wantNew, the
// created_at of the write that began first and committed last. Main's, over the seed of seedKeys
// and seedIDs, is wantMain, the created_at of the other write. The newest event is never later
// than main's, and main's is later by less than bound, the time from that start to that commit.
func requireNewestInsideBound(t *testing.T, database *store.Store, seedKeys, seedIDs []string, priority string, wantNew, wantMain time.Time, bound time.Duration) {
	t.Helper()
	newest, has := priorityReadNewestEvents(t, database, seedIDs, []string{})[priority]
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
