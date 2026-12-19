package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The tests of marks at commit: the event stream relay's read ahead of the safe horizon for its
// mark subscriptions (relayReadAhead, subscribeMarks), the list hub's intake of those marks
// (live_list_hub_marks.go), and the event-hold test hook (event_hold_hook.go). A mark the read
// ahead hands out comes as its event commits, whatever older event write is open, so a wait for
// one has no horizon to wait on (testwait); a wait for what the ordered feed publishes waits on
// the horizon (horizontest), and only once every hold the test made is released.

// subscribeMarksOn subscribes to relay's mark feed, cancelled when the test ends if not before.
func subscribeMarksOn(t *testing.T, relay *eventStreamRelay) relaySubscription {
	t.Helper()
	feed, err := relay.subscribeMarks(testwait.Context(t), listMarkBuffer)
	if err != nil {
		t.Fatalf("subscribe to the relay's marks: %v", err)
	}
	testcleanup.Add(t, feed.cancel)
	return feed
}

// markLog is every mark one feed was handed, by event id, and how many times each.
type markLog struct {
	feed   relaySubscription
	counts map[int64]int
	marks  map[int64]listMark
}

func newMarkLog(feed relaySubscription) *markLog {
	return &markLog{feed: feed, counts: map[int64]int{}, marks: map[int64]listMark{}}
}

func (log *markLog) record(t *testing.T, mark listMark, open bool) {
	t.Helper()
	if !open {
		t.Fatal("the relay's mark feed closed")
	}
	log.counts[mark.ID]++
	log.marks[mark.ID] = mark
}

// drain records every mark the feed holds now, waiting for none.
func (log *markLog) drain(t *testing.T) {
	t.Helper()
	for {
		select {
		case mark, open := <-log.feed.marks:
			log.record(t, mark, open)
		default:
			return
		}
	}
}

// awaitAhead records marks until the mark of id has come: a mark the read ahead hands out as its
// event commits, so its one bound is the test binary's deadline, however long the test holds the
// horizon.
func (log *markLog) awaitAhead(t *testing.T, id int64, what string) listMark {
	t.Helper()
	for log.counts[id] == 0 {
		mark := testwait.Receive(t, fmt.Sprintf("the mark of event %d, %s", id, what), log.feed.marks)
		if mark.ID == 0 {
			t.Fatalf("the relay's mark feed closed waiting for the mark of event %d, %s", id, what)
		}
		log.record(t, mark, true)
	}
	return log.marks[id]
}

// awaitOrdered records marks until the mark of id has come, an event whose mark the ordered feed
// hands out once the horizon passes it, so the wait is the horizon's.
func (log *markLog) awaitOrdered(t *testing.T, database *store.Store, id int64, what string) listMark {
	t.Helper()
	horizontest.PollInProcess(t, fmt.Sprintf("the mark of event %d, %s", id, what), database, func() bool {
		log.drain(t)
		return log.counts[id] > 0
	})
	return log.marks[id]
}

// requireOnce fails for each id of ids not marked exactly once.
func (log *markLog) requireOnce(t *testing.T, who string, ids ...int64) {
	t.Helper()
	for _, id := range ids {
		if count := log.counts[id]; count != 1 {
			t.Errorf("%s was marked of event %d %d times, want once", who, id, count)
		}
	}
}

// counterValue is the value /metrics gives the counter name, which has no labels: 0 before it
// counted anything.
func counterValue(t *testing.T, registry *metrics.Registry, name string) int64 {
	t.Helper()
	for line := range strings.SplitSeq(scrape(t, registry), "\n") {
		if value, ok := strings.CutPrefix(line, name+" "); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %s from %q: %v", name, line, err)
			}
			return count
		}
	}
	return 0
}

// newestEventOf is the id of issue's newest committed event of type eventType: the event a write
// of the test's own appended, which another event of the same write may follow in the log.
func newestEventOf(t *testing.T, database *store.Store, issue, eventType string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events where issue_key = $1 and type = $2`, issue, eventType).Scan(&id); err != nil {
		t.Fatalf("read %s's newest %s event: %v", issue, eventType, err)
	}
	if id == 0 {
		t.Fatalf("%s holds no %s event", issue, eventType)
	}
	return id
}

// openEventWrite appends an event of issue in a transaction it leaves open, through a broker of its
// own, as another owner's write does, and answers the event's id and the commit, which the test
// orders; a transaction the test never commits rolls back as the test ends. A row write of issue
// waits for it, so the test's other writes name other issues.
func openEventWrite(t *testing.T, database *store.Store, issue string) (int64, func()) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the open event write of %s: %v", issue, err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	event, err := events.NewBroker().Append(t.Context(), tx, model.Event{
		IssueKey: &issue,
		Type:     "test.open_write",
		Actor:    model.Actor{Kind: "session", ID: "seed"},
		Payload:  map[string]any{},
	})
	if err != nil {
		t.Fatalf("append the open event write of %s: %v", issue, err)
	}
	return event.ID, func() {
		t.Helper()
		if err := tx.Commit(context.Background()); err != nil {
			t.Fatalf("commit the event write of %s: %v", issue, err)
		}
	}
}

// holdEventLockWithoutAnID opens a transaction of Dispatch's own database that takes its
// transaction id and the lock an event insert takes on events, and inserts nothing: an event
// writer the horizon waits for (events.Horizon) that holds no event id, so it opens no gap for the
// read ahead. It holds the horizon back only for the observations whose observer took its
// transaction id after the hold's: a later observation proves every pending one whose id is below
// the oldest event writer it finds (Horizon.record), so an observation taken before the hold
// began is proven once the event writes open then have ended. A test that needs the horizon to
// stand below an event opens the hold before that event's write draws its id. It ends as
// holdEventWrite's does (endHold).
func holdEventLockWithoutAnID(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the event writer that holds no id: %v", err)
	}
	for _, statement := range []string{`select pg_current_xact_id()`, `lock table events in row exclusive mode`} {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			_ = tx.Rollback(context.Background())
			t.Fatalf("%s: %v", statement, err)
		}
	}
	return endHold(t, func() { _ = tx.Rollback(context.Background()) })
}

// setOpenGapLimit sets the read ahead's limit of open gaps through the list settings hook.
func setOpenGapLimit(t *testing.T, handler http.Handler, limit int) {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/live/_test/list-settings", map[string]any{"open_gap_limit": limit}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/live/_test/list-settings: status=%d body=%s", response.Code, response.Body.String())
	}
}

// markedListKind is a test list kind (testListKind) whose views take every mark, each of which it
// hands on to marks, so a test reads which events marked its views.
type markedListKind struct {
	*testListKind
	marks chan listMark
}

func newMarkedListKind(body testListBody) *markedListKind {
	return &markedListKind{testListKind: newTestListKind(body), marks: make(chan listMark, 4096)}
}

func (k *markedListKind) kind() listKind {
	kind := k.testListKind.kind()
	kind.marks = func(_ *listView, mark listMark) bool {
		select {
		case k.marks <- mark:
		default:
		}
		return true
	}
	return kind
}

// A list view takes the mark of a committed write at once, while an older event write of another
// owner stays open and holds the horizon back: its delta comes, and the ordered feed has not yet
// published the write's event.
func TestAListMarkComesAtCommitWhileAnOlderEventWriteStaysOpen(t *testing.T) {
	t.Parallel()
	kind := newMarkedListKind(rows(testListRow{ID: "a", Title: "a"}))
	rig := newLiveSocketRig(t, testServerOptions{listKinds: map[string]listKind{testListView: kind.kind()}}, nil)
	taken := make(chan struct{}, 8)
	rig.served.listHub.observe = func(note listHubNote) {
		if note.what == "marks taken" {
			taken <- struct{}{}
		}
	}
	issue := createPlainIssue(t, rig.handler, "TEST")
	client := rig.dialBuild(t, "dev", asUser("alice"))
	client.send(t, liveSubscribe("l", testListLiveView(testListView), ""))
	client.snapshot(t, "l")
	testwait.Receive(t, "the list hub's mark intake to take the relay's mark feed", taken)
	// The feed's take marks every view that takes marks, which reads again and answers nothing,
	// since nothing moved.
	testwait.Until(t, "the list view to be read since the feed was taken, and idle", func() (string, bool) {
		rig.served.listHub.mu.Lock()
		defer rig.served.listHub.mu.Unlock()
		for _, view := range rig.served.listHub.views {
			if view.marked || view.reading {
				return fmt.Sprintf("marked %t, reading %t", view.marked, view.reading), false
			}
		}
		return "idle", true
	})

	release := holdEventWrite(t, rig.database)
	kind.set(rows(testListRow{ID: "a", Title: "a, retitled"}))
	renameIssue(t, rig.handler, issue, "Renamed while an older event write is open")
	renamed := newestEventOf(t, rig.database, issue, "issue.updated")

	for {
		mark := testwait.Receive(t, "the mark of the retitle's event", kind.marks)
		if mark.ID == renamed {
			if mark.Type != "issue.updated" || mark.Issue != issue || mark.Project != "TEST" {
				t.Errorf("the retitle's mark = %+v, want issue.updated of %s in TEST", mark, issue)
			}
			break
		}
	}
	delta := client.delta(t, "l")
	requireRowChanges(t, "the delta the mark read", delta, []testListRow{{ID: "a", Title: "a, retitled"}}, nil)
	if published := relayPublished(rig.served.eventRelay); published >= renamed {
		t.Fatalf("the relay's ordered feed published through event %d while an older event write was open, want below the retitle's %d: the test held nothing", published, renamed)
	}
	release()
}

// One commit can announce more than a page of events with one notification. Its marks must all
// arrive before the older writer releases the horizon, not just the first page.
func TestACommitLargerThanAReadAheadPageMarksEveryEventWhileTheHorizonIsHeld(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	reads := reportRelayReads(served.eventRelay)
	log := newMarkLog(subscribeMarksOn(t, served.eventRelay))
	testwait.Receive(t, "the relay's initial LISTEN catch-up read, before the one commit", reads)

	release := holdEventWrite(t, database)
	const count = maxEventReplay + 5
	last := seedEvents(t, database, issue, count, 0)
	first := last - count + 1
	log.awaitAhead(t, last, "the last row of one commit larger than a read-ahead page, while the horizon is held")
	log.drain(t)
	for id := first; id <= last; id++ {
		log.requireOnce(t, "the mark subscriber before the hold ends", id)
	}
	if published := relayPublished(served.eventRelay); published >= first {
		t.Fatalf("the ordered feed published through %d while the hold stood, want below the commit's first event %d", published, first)
	}

	release()
	horizontest.PollInProcess(t, "the ordered feed to pass the entire commit", database, func() bool {
		return relayPublished(served.eventRelay) >= last
	})
	log.drain(t)
	for id := first; id <= last; id++ {
		log.requireOnce(t, "the mark subscriber after the ordered feed passed", id)
	}
}

// A full page queues a separate relay turn, each with one bounded statement. The ordered feed
// counts only the held event once it commits, not the burst whose marks already came ahead.
func TestReadAheadCountersCountOneStatementPerTurnAndOrderedMarksOnlyOnce(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{metrics: registry})
	issue := createPlainIssue(t, handler, "TEST")
	reads := reportRelayReads(served.eventRelay)
	log := newMarkLog(subscribeMarksOn(t, served.eventRelay))
	testwait.Receive(t, "the initial relay turn before counting the burst", reads)
	const turnsMetric = "envoy_dispatch_list_read_ahead_turns_total"
	const statementsMetric = "envoy_dispatch_list_read_ahead_statements_total"
	const orderedMetric = "envoy_dispatch_list_marks_ordered_total"
	beforeTurns := counterValue(t, registry, turnsMetric)
	beforeStatements := counterValue(t, registry, statementsMetric)
	beforeOrdered := counterValue(t, registry, orderedMetric)
	beforeAhead := counterValue(t, registry, listMarksAheadMetric)

	held, release := holdEventInsert(t, database)
	const count = maxEventReplay + 5
	last := seedEvents(t, database, issue, count, 0)
	log.awaitAhead(t, last, "the burst's second page before the held event commits")
	testwait.Until(t, "the burst's read-ahead publication to finish counting", func() (int64, bool) {
		got := counterValue(t, registry, listMarksAheadMetric) - beforeAhead
		return got, got >= count
	})
	for name, want := range map[string]int64{
		turnsMetric: beforeTurns + 2, statementsMetric: beforeStatements + 2, orderedMetric: beforeOrdered,
	} {
		if got := counterValue(t, registry, name); got != want {
			t.Errorf("after the burst, %s = %d, want %d", name, got, want)
		}
	}
	release()
	horizontest.PollInProcess(t, "the ordered feed to pass the burst after the held event commits", database, func() bool {
		return relayPublished(served.eventRelay) >= last
	})
	log.drain(t)
	log.requireOnce(t, "the held event's mark", held)
	for id := last - count + 1; id <= last; id++ {
		log.requireOnce(t, "the burst's mark", id)
	}
	if got := counterValue(t, registry, orderedMetric); got != beforeOrdered+1 {
		t.Errorf("ordered marks = %d, want %d: only the held event was not marked ahead", got, beforeOrdered+1)
	}
}

// Every event of the log reaches each mark subscriber exactly once: those marked ahead while
// writes stay open, the open writes once they commit, two of whose gaps (one that never commits)
// the limit of 1 dropped, and the ones after them. The ordered feed marks none that the read
// ahead marked, and the read ahead marks none twice.
func TestEachEventMarksEachListSubscriberOnce(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true})
	first := createPlainIssue(t, handler, "TEST")
	second := createPlainIssue(t, handler, "OTHER")
	written := createPlainIssue(t, handler, "THIRD")
	setOpenGapLimit(t, handler, 1)
	logs := []*markLog{newMarkLog(subscribeMarksOn(t, served.eventRelay)), newMarkLog(subscribeMarksOn(t, served.eventRelay))}
	start := eventHead(t, database)

	held := holdEventWrite(t, database)
	low, commitLow := openEventWrite(t, database, first)
	high, commitHigh := openEventWrite(t, database, second)
	var ahead []int64
	for range 3 {
		ahead = append(ahead, seedEvents(t, database, written, 1, 0))
	}
	for _, log := range logs {
		for _, id := range ahead {
			log.awaitAhead(t, id, "committed while two writes are open")
		}
	}
	commitHigh()
	for _, log := range logs {
		log.awaitAhead(t, high, "the newer open write, committed while the older is open")
	}
	commitLow()
	held()
	last := seedEvents(t, database, written, 1, 0)
	for _, log := range logs {
		log.awaitOrdered(t, database, low, "the older open write, whose gap the limit dropped")
		log.awaitOrdered(t, database, last, "the event after the holds")
	}

	rows, err := database.Pool.Query(t.Context(), `select id from events where id > $1 order by id`, start)
	if err != nil {
		t.Fatalf("read the log's ids: %v", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("read the log's ids: %v", err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if !slices.Contains(ids, low) || !slices.Contains(ids, high) {
		t.Fatalf("the log above %d holds %v, which misses the open writes %d and %d", start, ids, low, high)
	}
	for index, log := range logs {
		log.drain(t)
		log.requireOnce(t, fmt.Sprintf("mark subscriber %d", index), ids...)
		for id, count := range log.counts {
			if id > start && !slices.Contains(ids, id) {
				t.Errorf("mark subscriber %d was marked %d times of event %d, which the log does not hold", index, count, id)
			}
		}
	}
}

// Past the limit of open gaps, the oldest gap is dropped and counted, and its event's mark comes
// from the ordered feed once the horizon passes it: not when it commits, as the gap the read ahead
// keeps does.
func TestAGapPastTheLimitIsMarkedWhenTheHorizonPassesIt(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, metrics: registry})
	first := createPlainIssue(t, handler, "TEST")
	second := createPlainIssue(t, handler, "OTHER")
	written := createPlainIssue(t, handler, "THIRD")
	setOpenGapLimit(t, handler, 1)
	log := newMarkLog(subscribeMarksOn(t, served.eventRelay))
	dropped := counterValue(t, registry, listGapsDroppedMetric)

	// An event writer that holds no id holds the horizon back from here until it ends, and opens
	// no gap: every observation that sees the two writes below takes its transaction id after the
	// hold's, so none is proven while the hold stands, and the ordered feed publishes nothing above
	// the log's present head until the hold ends.
	release := holdEventLockWithoutAnID(t, database)
	low, commitLow := openEventWrite(t, database, first)
	high, commitHigh := openEventWrite(t, database, second)
	above := seedEvents(t, database, written, 1, 0)
	log.awaitAhead(t, above, "committed above two open writes")
	if got := counterValue(t, registry, listGapsDroppedMetric); got != dropped+1 {
		t.Fatalf("the gaps dropped = %d after two gaps opened past a limit of 1, want %d", got, dropped+1)
	}

	commitHigh()
	log.awaitAhead(t, high, "the kept gap, as it commits")
	commitLow()
	fence := seedEvents(t, database, written, 1, 0)
	log.awaitAhead(t, fence, "committed after the dropped gap's write")
	log.drain(t)
	if log.counts[low] != 0 {
		t.Fatalf("the dropped gap's event %d was marked as it committed, while the horizon stood below it (the ordered feed published through %d)", low, relayPublished(served.eventRelay))
	}
	if published := relayPublished(served.eventRelay); published >= low {
		t.Fatalf("the ordered feed published through %d while the hold stood, at or above the dropped gap's event %d: the hold held nothing", published, low)
	}
	release()
	log.awaitOrdered(t, database, low, "the dropped gap's, once the horizon passes it")
	log.drain(t)
	log.requireOnce(t, "the mark subscriber", low, high, above, fence)
	if got := counterValue(t, registry, listGapsDroppedMetric); got != dropped+1 {
		t.Errorf("the gaps dropped = %d at the end, want %d", got, dropped+1)
	}
}

// awaitMarkingTurnEnd waits for the end of the relay turn whose read ahead handed out the mark the
// test took last, so that every mark of that turn is in the feed: it drops every read reported so
// far, and the next report is that turn's or a later one's, since run reports a read once its read
// ahead has returned (eventStreamRelay.afterRead). While the horizon is held below an id the relay
// observed, its re-reads keep reporting.
func awaitMarkingTurnEnd(t *testing.T, reads <-chan relayRead, turn string) {
	t.Helper()
	drainRelayReads(reads)
	testwait.Receive(t, "a relay read reported after "+turn, reads)
}

// Past its limit, the read ahead reads no new rows, and each event it did not read is marked once,
// by the ordered feed, when the horizon passes it: with a limit of 3, of five events committed in
// one transaction while the horizon is held, the lowest three are marked as they commit and the
// other two not until the hold ends, the turn that read the three counts as held on /metrics, and
// at the end each of the five has been marked once.
func TestTheReadAheadMarksNoMorePastItsLimit(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{metrics: registry})
	const limit, count = 3, 5
	// The test lowers the override to 3 below, so this is where the production bound itself is
	// held: with no override, the read ahead's limit is listMarkedLimit.
	if got := served.eventRelay.markedLimit; got != 0 {
		t.Fatalf("the relay starts with a read-ahead limit override of %d, want 0, which reads ahead up to listMarkedLimit, the approved bound", got)
	}
	if listMarkedLimit != 10_000 {
		t.Fatalf("listMarkedLimit is %d, want the approved bound of 10_000 marked ids and open gaps", listMarkedLimit)
	}
	if maxEventReplay != 1_000 {
		t.Fatalf("maxEventReplay is %d, want the approved read-ahead page of 1_000 rows", maxEventReplay)
	}
	served.eventRelay.markedLimit = limit
	issue := createPlainIssue(t, handler, "TEST")
	reads := reportRelayReads(served.eventRelay)
	log := newMarkLog(subscribeMarksOn(t, served.eventRelay))
	testwait.Receive(t, "the relay's initial LISTEN catch-up read, before the held commit", reads)
	held := counterValue(t, registry, listReadAheadHeldMetric)

	// An event writer that holds no id holds the horizon back from here until it ends, and opens
	// no gap: the limit counts the marked ids alone, and the ordered feed publishes none of the
	// five while it stands.
	release := holdEventLockWithoutAnID(t, database)
	last := seedEvents(t, database, issue, count, 0)
	first := last - count + 1
	log.awaitAhead(t, first+limit-1, "the last of the five the limit leaves room for, while the horizon is held")
	awaitMarkingTurnEnd(t, reads, "the turn that read the five events' commit ahead")
	log.drain(t)
	if published := relayPublished(served.eventRelay); published >= first {
		t.Fatalf("the ordered feed published through %d while the hold stood, at or above the first event %d: the hold held nothing", published, first)
	}
	for id := first; id <= last; id++ {
		want := 1
		if id >= first+limit {
			want = 0
		}
		if got := log.counts[id]; got != want {
			t.Errorf("while the horizon is held, event %d was marked %d times, want %d: a limit of %d leaves room for the lowest %d of the %d", id, got, want, limit, limit, count)
		}
	}
	if got := counterValue(t, registry, listReadAheadHeldMetric) - held; got < 1 {
		t.Errorf("the relay turns the limit held rose by %d while the horizon is held, want at least 1", got)
	}

	release()
	horizontest.PollInProcess(t, "the ordered feed to pass the five events", database, func() bool {
		return relayPublished(served.eventRelay) >= last
	})
	log.drain(t)
	for id := first; id <= last; id++ {
		log.requireOnce(t, "the mark subscriber once the ordered feed passed the five events", id)
	}
}

// An open gap counts against the limit as a marked id does, since the read that finds its event
// marks it and keeps its id: with a limit of 3 and the horizon held, an event write W that stays
// open below E1 leaves room for one more new row, so of E2 and E3, committed together, only E2 is
// marked as they commit. W's event is marked as it commits, through its gap, which leaves no room
// for E3, and E3's mark comes from the ordered feed once the hold ends: each of the four events
// is marked once.
func TestTheReadAheadCountsOpenGapsAgainstItsLimit(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	served.eventRelay.markedLimit = 3
	open := createPlainIssue(t, handler, "TEST")
	written := createPlainIssue(t, handler, "OTHER")
	reads := reportRelayReads(served.eventRelay)
	log := newMarkLog(subscribeMarksOn(t, served.eventRelay))
	testwait.Receive(t, "the relay's initial LISTEN catch-up read, before the held writes", reads)

	// An event writer that holds no id holds the horizon back from here until it ends, and opens
	// no gap, so W's id is the one gap the read ahead holds open.
	release := holdEventLockWithoutAnID(t, database)
	w, commitW := openEventWrite(t, database, open)
	e1 := seedEvents(t, database, written, 1, 0)
	log.awaitAhead(t, e1, "E1's, committed above the open write W")
	e3 := seedEvents(t, database, written, 2, 0)
	e2 := e3 - 1
	log.awaitAhead(t, e2, "E2's, the one new row the limit leaves room for beside E1 and W's gap")
	awaitMarkingTurnEnd(t, reads, "the turn that read E2 ahead")
	log.drain(t)
	if got := log.counts[e3]; got != 0 {
		t.Errorf("E3, event %d, was marked %d times as it committed, want none: E1, E2 and W's open gap fill the limit of 3", e3, got)
	}

	commitW()
	log.awaitAhead(t, w, "W's, as it commits")
	awaitMarkingTurnEnd(t, reads, "the turn that read W's gap")
	log.drain(t)
	if published := relayPublished(served.eventRelay); published >= w {
		t.Fatalf("the ordered feed published through %d while the hold stood, at or above W's event %d: the hold held nothing", published, w)
	}
	if got := log.counts[e3]; got != 0 {
		t.Errorf("E3, event %d, was marked %d times once W committed, want none: W's event moved from the open gaps to the marked ids, which leaves no room", e3, got)
	}
	log.requireOnce(t, "the mark subscriber while the horizon is held", w, e1, e2)

	release()
	horizontest.PollInProcess(t, "the ordered feed to pass E3", database, func() bool {
		return relayPublished(served.eventRelay) >= e3
	})
	log.drain(t)
	log.requireOnce(t, "the mark subscriber once the ordered feed passed E3", w, e1, e2, e3)
}

// marksBothWays is the marks of every committed event above after, read both ways: as the ordered
// feed builds them (listMarkOf of each event the relay's page reads), in id order, and as the read
// ahead reads them (readMarksAhead), by id. The page is read first, so the read ahead, a later
// statement, reads every event the page holds, and maybe events that committed since.
func marksBothWays(t *testing.T, served *server, database *store.Store, after int64) ([]listMark, map[int64]listMark) {
	t.Helper()
	var afterAt time.Time
	if after > 0 {
		if err := database.Pool.QueryRow(t.Context(), `select created_at from events where id = $1`, after).Scan(&afterAt); err != nil {
			t.Fatalf("read the created_at of event %d: %v", after, err)
		}
	}
	page, err := served.eventRelay.page(t.Context(), after, afterAt, newestCommittedEvent(t, database))
	if err != nil {
		t.Fatalf("read the ordered feed's page above event %d: %v", after, err)
	}
	ordered := make([]listMark, len(page))
	for index, event := range page {
		ordered[index] = listMarkOf(event)
	}
	read, err := served.readMarksAhead(t.Context(), after, maxEventReplay, nil, 0, time.Time{})
	if err != nil {
		t.Fatalf("read the marks ahead above event %d: %v", after, err)
	}
	ahead := make(map[int64]listMark, len(read))
	for _, mark := range read {
		ahead[mark.ID] = mark
	}
	return ordered, ahead
}

// describeMark is mark with its changed as text.
func describeMark(mark listMark) string {
	return fmt.Sprintf("%+v (changed %s)", mark, mark.Changed)
}

// A mark the read ahead reads (readMarksAhead) is the mark the ordered feed builds of the same
// event (listMarkOf of the event the relay's page reads), field for field, for every event of a write
// of each kind a list kind's rule reads: an ask event (its ask, its session actor, its issue and
// project), a comment that names its ask (ask_id), an issue.updated (changed), a document's event
// (its document, and its project through the document), the reader's snooze (login, changed), a
// move of a project's default assignee (the payload's project), a reference change that names an
// ask (cited), and one that cut asks past its limit, whose entries include shapes no write makes
// (cut, and the asks ->> reads of them). Each row also holds the field it is about, so a field
// both sides leave empty fails it.
func TestAMarkReadAheadIsTheMarkTheOrderedFeedBuildsOfTheSameEvent(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	seedPeople(t, database, inboxReader, inboxOther)
	createInboxProject(t, handler, "TEST", inboxReader)
	issue := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Marked work"})
	other := createInboxIssue(t, handler, inboxReader, map[string]any{"project": "TEST", "title": "Other work"})
	document := createProjectDocument(t, handler, "TEST", "Design notes", "# Design notes\n")
	target := createIssueDocument(t, handler, issue, "target.md", "# Target\n")
	const session = "session-0123456789abcdef"
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	// ask is the ask the first row opens, which the rows after it name when they run; removed is
	// the untouched document the removal row makes and removes.
	var ask string
	var removed model.Artifact
	as := func(t *testing.T, what, method, target string, body any, want int) {
		t.Helper()
		requireStatus(t, what, dispatchRequest(t, handler, method, target, body, inboxReader), want)
	}
	for _, row := range []struct {
		name  string
		write func(t *testing.T)
		holds func(mark listMark) bool
	}{
		{"an ask event", func(t *testing.T) { ask = openAskAs(t, handler, issue, session, "Ship it?") },
			func(mark listMark) bool {
				return mark.Type == "ask.opened" && mark.Ask == ask && mark.ActorKind == "session" && mark.ActorID == session &&
					mark.Issue == issue && mark.Project == "TEST"
			}},
		{"a comment that names its ask", func(t *testing.T) { replyToAskAs(t, handler, issue, ask, "session-replier", "A reply.") },
			func(mark listMark) bool { return mark.Type == "comment.created" && mark.Ask == ask }},
		{"an issue.updated", func(t *testing.T) {
			as(t, "retitle the issue", http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"title": "Marked work, renamed"}, http.StatusOK)
		}, func(mark listMark) bool { return mark.Type == "issue.updated" && changedHolds(mark.Changed, "title") }},
		{"a document's event", func(t *testing.T) {
			as(t, "rename the document", http.MethodPatch, "/api/v1/artifacts/"+document.ID, map[string]any{"name": "Design notes, renamed"}, http.StatusOK)
		}, func(mark listMark) bool {
			return mark.Type == "artifact.renamed" && mark.Document == document.ID && mark.TargetDocument == document.ID && mark.Project == "TEST"
		}},
		{"the reader's snooze", func(t *testing.T) {
			as(t, "snooze the ask", http.MethodPut, "/api/v1/me/asks/"+ask+"/snooze", map[string]any{"snoozed_until": future}, http.StatusOK)
		}, func(mark listMark) bool {
			return mark.Type == "user_state.updated" && mark.Login == inboxReader && changedHolds(mark.Changed, "snoozed")
		}},
		{"a move of a project's default assignee", func(t *testing.T) {
			as(t, "move the default assignee", http.MethodPut, "/api/v1/projects/TEST/default-assignee", map[string]any{"assignee": inboxOther}, http.StatusOK)
		}, func(mark listMark) bool {
			return mark.Type == "settings.project_default_assignee.updated" && mark.PayloadProject == "TEST"
		}},
		{"a project's gated steps", func(t *testing.T) {
			publishGatedSteps(t, handler, "TEST", []string{model.GatedStepSpec})
		}, func(mark listMark) bool {
			return mark.Type == "project.updated" && mark.Project == "TEST" && changedHolds(mark.Changed, "gated_steps")
		}},
		{"a project's default repository", func(t *testing.T) {
			setDefaultRepository(t, handler, "TEST", "acme/widgets")
		}, func(mark listMark) bool {
			return mark.Type == "project.updated" && mark.Project == "TEST" && changedHolds(mark.Changed, "default_repo")
		}},
		{"a project's proven sessions", func(t *testing.T) {
			as(t, "turn proven sessions on", http.MethodPut, "/api/v1/projects/TEST/proven-sessions", nil, http.StatusOK)
		}, func(mark listMark) bool {
			return mark.Type == "project.updated" && mark.Project == "TEST" && changedHolds(mark.Changed, "proven_sessions")
		}},
		{"an ordinary issue document create", func(t *testing.T) {
			createIssueDocument(t, handler, issue, "notes.md", "# Notes\n")
		}, func(mark listMark) bool {
			return mark.Type == "artifact.created" && mark.Issue == issue && !mark.GateDocument
		}},
		{"a Verification document create", func(t *testing.T) {
			createIssueDocument(t, handler, issue, "verification.md", "# Verification\n")
		}, func(mark listMark) bool {
			return mark.Type == "artifact.created" && mark.Issue == issue && mark.GateDocument
		}},
		{"an issue document's version", func(t *testing.T) {
			requireStatus(t, "version the target document", issueDocumentUpload(t, handler, issue, "target.md",
				"# Target\n\nA new version.\n"), http.StatusCreated)
		}, func(mark listMark) bool {
			return mark.Type == "artifact.version" && mark.Document == "" && mark.Issue == issue && mark.TargetDocument == target.ID
		}},
		{"an issue document's rename", func(t *testing.T) {
			as(t, "rename the target document", http.MethodPatch, "/api/v1/artifacts/"+target.ID,
				map[string]any{"name": "Target, renamed"}, http.StatusOK)
		}, func(mark listMark) bool {
			return mark.Type == "artifact.renamed" && mark.Document == "" && mark.TargetDocument == target.ID
		}},
		{"an issue document's approval", func(t *testing.T) {
			reviewDocument(t, handler, target.ID, inboxReader, "approved", "")
		}, func(mark listMark) bool {
			return mark.Type == "artifact.approved" && mark.Document == "" && mark.TargetDocument == target.ID
		}},
		{"an issue document's requested changes", func(t *testing.T) {
			reviewDocument(t, handler, target.ID, inboxReader, "changes_requested", "Revise the target.")
		}, func(mark listMark) bool {
			return mark.Type == "artifact.changes_requested" && mark.Document == "" && mark.TargetDocument == target.ID
		}},
		{"an issue document's retirement", func(t *testing.T) {
			retireTestDocument(t, database, target.ID)
		}, func(mark listMark) bool {
			return mark.Type == "document.retired" && mark.Document == "" && mark.TargetDocument == target.ID
		}},
		{"an issue document's removal", func(t *testing.T) {
			removed = emptyDocument(t, handler, issue, "Removed notes")
			as(t, "remove the unreferenced document", http.MethodDelete, "/api/v1/artifacts/"+removed.ID, nil, http.StatusNoContent)
		}, func(mark listMark) bool {
			return mark.Type == "artifact.removed" && mark.Document == "" && mark.TargetDocument == removed.ID
		}},
		{"a reference change that names an ask", func(t *testing.T) {
			requireStatus(t, "cite the ask in a comment", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+other+"/comments", map[string]any{
				"body": "Waiting on dispatch://" + issue + "/ask/" + ask + ".", "actor": sessionActor(),
			}), http.StatusCreated)
		}, func(mark listMark) bool {
			return mark.Type == "comment.created" && slices.Equal(mark.Cited, []string{ask}) && !mark.CitedCut
		}},
		{"a reference change that cut asks", func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the write of a cut reference change: %v", err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := events.NewBroker().Append(t.Context(), tx, model.Event{
				IssueKey: &other,
				Type:     "test.references_cut",
				Actor:    model.Actor{Kind: "session", ID: session},
				Payload: map[string]any{
					model.ReferencesChangedKey: []any{
						map[string]any{"kind": "issue", "id": other}, map[string]any{"kind": "ask", "id": "cited-ask"},
						map[string]any{"kind": "ask"}, "stray", nil, map[string]any{"kind": "ask", "id": 7},
					},
					model.ReferencesChangedTruncatedKey:      true,
					model.ReferencesChangedTruncatedKindsKey: []string{"issue", "ask"},
				},
			}); err != nil {
				t.Fatalf("append a cut reference change: %v", err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatalf("commit a cut reference change: %v", err)
			}
		}, func(mark listMark) bool { return mark.CitedCut && slices.Equal(mark.Cited, []string{"cited-ask", "7"}) }},
	} {
		before := newestCommittedEvent(t, database)
		row.write(t)
		ordered, ahead := marksBothWays(t, served, database, before)
		held := false
		for _, mark := range ordered {
			read, found := ahead[mark.ID]
			if !found {
				t.Errorf("%s: the read ahead read no mark of event %d, whose mark the ordered feed built as %s", row.name, mark.ID, describeMark(mark))
				continue
			}
			if !reflect.DeepEqual(read, mark) {
				t.Errorf("%s: the read ahead's mark is %s, the ordered feed's %s", row.name, describeMark(read), describeMark(mark))
			}
			held = held || (row.holds(read) && row.holds(mark))
		}
		if !held {
			described := make([]string, len(ordered))
			for index, mark := range ordered {
				described[index] = describeMark(mark)
			}
			t.Errorf("%s: no mark of the write's events holds what the row is about: %s", row.name, strings.Join(described, "; "))
		}
	}
	// Older writers can omit identity, and malformed JSON values cannot identify a target.
	// Both paths keep the envelope owner independently of the payload target.
	for _, eventType := range []string{
		"artifact.created", "artifact.renamed", "artifact.removed", "artifact.version",
		"artifact.approved", "artifact.changes_requested", "document.retired",
	} {
		nested := eventType == "artifact.created" || eventType == "artifact.renamed" || eventType == "artifact.removed"
		for _, value := range []string{fmt.Sprintf("%q", target.ID), fmt.Sprintf("%q", strings.ToUpper(target.ID)),
			`null`, `7`, `[]`, `{}`, `""`, `"not-a-uuid"`, "", "payload array", "payload null"} {
			t.Run(eventType+"/"+value, func(t *testing.T) {
				payload := `{}`
				if value == "payload array" {
					payload = `[]`
				} else if value == "payload null" {
					payload = `null`
				} else if value != "" {
					if nested {
						payload = `{"artifact":{"id":` + value + `}}`
					} else {
						payload = `{"artifact_id":` + value + `}`
					}
				}
				before := newestCommittedEvent(t, database)
				tx, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(context.Background()) }()
				event := documentOwner(document.ID).event(eventType,
					model.Actor{Kind: "user", ID: inboxReader}, json.RawMessage(payload))
				written, err := events.NewBroker().Append(t.Context(), tx, event)
				if err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				ordered, ahead := marksBothWays(t, served, database, before)
				if len(ordered) != 1 || ordered[0].ID != written.ID {
					t.Fatalf("the ordered feed built %v, want event %d alone", ordered, written.ID)
				}
				mark := ordered[0]
				read, found := ahead[mark.ID]
				if !found || !reflect.DeepEqual(read, mark) {
					t.Fatalf("ordered %s, ahead %s (found %t)", describeMark(mark), describeMark(read), found)
				}
				want := ""
				if value == fmt.Sprintf("%q", target.ID) || value == fmt.Sprintf("%q", strings.ToUpper(target.ID)) {
					want = target.ID
				}
				if mark.TargetDocument != want || mark.Document != document.ID {
					t.Errorf("target = %q, owner = %q; want target %q and owner %q", mark.TargetDocument, mark.Document, want, document.ID)
				}
			})
		}
	}
}

func TestArtifactCreateMarksUseTheSameGateIdentityOnBothPaths(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	for _, row := range []struct {
		name, payload string
		gate          bool
		role          string
	}{
		{"ordinary", `{"artifact":{"primary":false,"slug":"notes"}}`, false, ""},
		{"primary", `{"artifact":{"primary":true,"slug":"spec"}}`, true, model.GatedStepSpec},
		{"Verification role", `{"artifact":{"primary":false,"role":"verification","slug":"renamed"}}`, true, model.GatedStepCriteria},
		{"old Verification slug", fmt.Sprintf(`{"artifact":{"primary":false,"slug":%q}}`, model.RoleDocumentSlugs[model.ArtifactRoleVerification]), true, model.GatedStepCriteria},
		{"role overrides slug", fmt.Sprintf(`{"artifact":{"primary":false,"role":"plan","slug":%q}}`, model.RoleDocumentSlugs[model.ArtifactRoleVerification]), false, ""},
		{"retired old slug", fmt.Sprintf(`{"artifact":{"primary":false,"slug":%q,"retired":true}}`, model.RoleDocumentSlugs[model.ArtifactRoleVerification]), false, ""},
		{"missing metadata", `{}`, true, ""},
		{"missing primary", `{"artifact":{"slug":"notes"}}`, true, ""},
		{"missing role and slug", `{"artifact":{"primary":false}}`, true, ""},
		{"malformed primary", `{"artifact":{"primary":"false","slug":"notes"}}`, true, ""},
		{"malformed role", `{"artifact":{"primary":false,"role":7,"slug":"notes"}}`, true, ""},
		{"malformed slug", `{"artifact":{"primary":false,"slug":7}}`, true, ""},
		{"malformed retired", `{"artifact":{"primary":false,"slug":"notes","retired":"false"}}`, true, ""},
		{"malformed id with ordinary metadata", `{"artifact":{"id":[],"primary":false,"slug":"notes"}}`, false, ""},
		{"null artifact", `{"artifact":null}`, true, ""},
		{"malformed artifact", `{"artifact":[]}`, true, ""},
		{"malformed payload", `[]`, true, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := newestCommittedEvent(t, database)
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			event, err := events.NewBroker().Append(t.Context(), tx, issueOwner(issue).event(
				"artifact.created", model.Actor{Kind: "user", ID: inboxReader}, json.RawMessage(row.payload)))
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			ordered, ahead := marksBothWays(t, served, database, before)
			if len(ordered) != 1 || ordered[0].ID != event.ID {
				t.Fatalf("the ordered feed built %v, want event %d alone", ordered, event.ID)
			}
			mark := ordered[0]
			read, found := ahead[event.ID]
			if !found || !reflect.DeepEqual(mark, read) {
				t.Fatalf("ordered %s, ahead %s (found %t)", describeMark(mark), describeMark(read), found)
			}
			if mark.GateDocument != row.gate {
				t.Errorf("GateDocument = %t, want %t", mark.GateDocument, row.gate)
			}
			if mark.GateRole != row.role {
				t.Errorf("GateRole = %q, want %q", mark.GateRole, row.role)
			}
		})
	}
}

// While a write stays open for 30 notifications, each read ahead reads the rows above its mark and
// its open gaps alone: the rows read ahead rise by the 30 new rows, not by every row above the
// cursor at each notification.
func TestTheReadAheadReadsOnlyTheRowsAboveItsMarkAndItsOpenGaps(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{metrics: registry})
	issue := createPlainIssue(t, handler, "TEST")
	log := newMarkLog(subscribeMarksOn(t, served.eventRelay))
	before := counterValue(t, registry, listRowsReadAheadMetric)

	release := holdEventWrite(t, database)
	const notifications = 30
	for range notifications {
		id := seedEvents(t, database, issue, 1, 0)
		log.awaitAhead(t, id, "committed while a write is open")
	}
	if got := counterValue(t, registry, listRowsReadAheadMetric) - before; got != notifications {
		t.Errorf("the rows read ahead rose by %d over %d notifications of one new row each, want %d", got, notifications, notifications)
	}
	if got := counterValue(t, registry, listMarksAheadMetric); got != notifications {
		t.Errorf("the marks taken ahead = %d, want %d", got, notifications)
	}
	release()
}

// An ownerless event, a message between sessions with owner sequence 0, is marked as an owned
// event is: at once as it commits while a write is open, with its type and actor, and once.
func TestAnOwnerlessEventMarksAsAnOwnedEventDoes(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	feed, _, _ := subscribeRelay(t, served.eventRelay)
	log := newMarkLog(subscribeMarksOn(t, served.eventRelay))
	const sender, recipient = "session-sender-0001", "session-recipient-0001"
	message := func() int64 {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the message: %v", err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		target := "session:" + recipient
		appended, err := deps.Events.Append(t.Context(), tx, model.Event{
			Type:  "message.created",
			Actor: model.Actor{Kind: "session", ID: sender},
			Payload: model.Message{
				ID: "6aa5f170-2fe7-4444-a65a-01da43530be2", Author: model.Actor{Kind: "session", ID: sender},
				Body: "between sessions", Target: &target, CreatedAt: time.Now(),
			},
		})
		if err != nil {
			t.Fatalf("append the message between sessions: %v", err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatalf("commit the message between sessions: %v", err)
		}
		return appended.ID
	}
	requireMarks := func(t *testing.T, ownerless, owned listMark) {
		t.Helper()
		if ownerless.Type != "message.created" || ownerless.ActorKind != "session" || ownerless.ActorID != sender ||
			ownerless.OwnerSeq != 0 || ownerless.Issue != "" || ownerless.Document != "" || ownerless.Project != "" {
			t.Errorf("the ownerless message's mark = %+v, want message.created by session %s, owner sequence 0, naming no owner", ownerless, sender)
		}
		if owned.Type != "issue.updated" || owned.ActorKind != "user" || owned.ActorID != "alice" ||
			owned.OwnerSeq == 0 || owned.Issue != issue || owned.Project != "TEST" {
			t.Errorf("the retitle's mark = %+v, want issue.updated of %s in TEST by alice, with its owner sequence", owned, issue)
		}
	}

	release := holdEventWrite(t, database)
	ownerless := message()
	renameIssue(t, handler, issue, "Renamed beside a message between sessions")
	owned := newestEventOf(t, database, issue, "issue.updated")
	requireMarks(t, log.awaitAhead(t, ownerless, "the message between sessions, while a write is open"),
		log.awaitAhead(t, owned, "the retitle, while a write is open"))
	release()

	// Once the horizon passes them, the ordered feed publishes both and marks neither again, and
	// the same events committed with nothing open are marked alike.
	again := message()
	renameIssue(t, handler, issue, "Renamed with nothing open")
	renamed := newestEventOf(t, database, issue, "issue.updated")
	horizontest.PollInProcess(t, fmt.Sprintf("the events subscription to be sent event %d", renamed), database, func() bool {
		for {
			select {
			case event := <-feed:
				if event.Event.ID == renamed {
					return true
				}
			default:
				return false
			}
		}
	})
	requireMarks(t, log.awaitOrdered(t, database, again, "the message committed with nothing open"),
		log.awaitOrdered(t, database, renamed, "the retitle committed with nothing open"))
	log.drain(t)
	log.requireOnce(t, "the mark subscriber", ownerless, owned, again, renamed)
}

// relayedThrough reads subscription's events until event last, failing on one out of id order,
// and answers every event above after: the ordered feed, so the wait is the horizon's.
func relayedThrough(t *testing.T, database *store.Store, subscription <-chan relayedEvent, after, last int64) []relayedEvent {
	t.Helper()
	var got []relayedEvent
	previous := after
	horizontest.PollInProcess(t, fmt.Sprintf("the events subscription to be sent event %d", last), database, func() bool {
		for {
			select {
			case event, open := <-subscription:
				if !open {
					t.Fatal("the events subscription ended")
				}
				if event.Event.ID <= previous {
					if event.Event.ID > after {
						t.Fatalf("the events subscription was sent event %d after %d", event.Event.ID, previous)
					}
					continue
				}
				previous = event.Event.ID
				got = append(got, event)
				if previous == last {
					return true
				}
			default:
				return false
			}
		}
	})
	return got
}

// An events subscription is sent the same frames, in the same order, on a process whose relay
// marks ahead for a mark subscriber as on one whose relay has none: events committed out of id
// order around an open write, marked ahead on the first, each reach both feeds once, byte for byte.
func TestTheEventFeedIsTheSameWithAMarkSubscriber(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	open := createPlainIssue(t, handler, "TEST")
	written := createPlainIssue(t, handler, "OTHER")
	_, plain := secondProcess(t, database)
	marked, _, markedHead := subscribeRelay(t, served.eventRelay)
	log := newMarkLog(subscribeMarksOn(t, served.eventRelay))
	unmarked, _, unmarkedHead := subscribeRelay(t, plain)

	low, commitLow := openEventWrite(t, database, open)
	var ahead []int64
	for range 3 {
		ahead = append(ahead, seedEvents(t, database, written, 1, 0))
	}
	for _, id := range ahead {
		log.awaitAhead(t, id, "committed while a write is open")
	}
	commitLow()
	renameIssue(t, handler, written, "Renamed after the open write")
	last := eventHead(t, database)

	after := max(markedHead, unmarkedHead)
	withMarks := relayedThrough(t, database, marked, after, last)
	without := relayedThrough(t, database, unmarked, after, last)
	ids := func(relayed []relayedEvent) []int64 {
		var got []int64
		for _, event := range relayed {
			got = append(got, event.Event.ID)
		}
		return got
	}
	if !slices.Equal(ids(withMarks), ids(without)) {
		t.Fatalf("the feed with a mark subscriber was sent %v, the feed without %v", ids(withMarks), ids(without))
	}
	if !slices.Contains(ids(withMarks), low) || !slices.Contains(ids(withMarks), ahead[0]) {
		t.Fatalf("the feeds were sent %v, which misses the open write %d or an event marked ahead %d", ids(withMarks), low, ahead[0])
	}
	for index := range withMarks {
		if string(withMarks[index].Encoded) != string(without[index].Encoded) {
			t.Errorf("event %d's frame with a mark subscriber = %s, without = %s", withMarks[index].Event.ID, withMarks[index].Encoded, without[index].Encoded)
		}
	}
}

// A reset of the event log ends the relay's generation, and its read ahead with it: the next mark
// subscription reads ahead from the new log's cursor, so an event of the new log, whose id is far
// below the old log's, is marked as it commits while a write is open.
func TestALogResetStartsTheReadAheadAgainFromTheNewCursor(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	feed := subscribeMarksOn(t, served.eventRelay)
	log := newMarkLog(feed)
	release := holdEventWrite(t, database)
	old := seedEvents(t, database, issue, 20, 0)
	log.awaitAhead(t, old, "the old log's newest, while a write is open")
	release()

	if _, err := database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	// The refill's commit wakes the relay, whose read finds the reset and ends its generation.
	seedEvents(t, database, issue, 1, 0)
	horizontest.PollInProcess(t, "the mark feed open across the reset to close", database, func() bool {
		for {
			select {
			case _, open := <-feed.marks:
				if !open {
					return true
				}
			default:
				return false
			}
		}
	})

	log = newMarkLog(subscribeMarksOn(t, served.eventRelay))
	release = holdEventWrite(t, database)
	refilled := seedEvents(t, database, issue, 1, 0)
	if refilled >= old {
		t.Fatalf("event %d of the new log is not below the old log's %d, so this test proves nothing", refilled, old)
	}
	log.awaitAhead(t, refilled, "the new log's, while a write is open")
	release()
}

// A relay whose generation holds no mark subscription reads nothing ahead, while an events
// subscription keeps it running and a write holds the horizon back; once a mark subscription
// stands, the same relay reads ahead.
func TestARelayWithNoMarkSubscriberReadsNothingAhead(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{metrics: registry})
	issue := createPlainIssue(t, handler, "TEST")
	reads := reportRelayReads(served.eventRelay)
	subscribeRelay(t, served.eventRelay)

	release := holdEventWrite(t, database)
	drainRelayReads(reads)
	committed := seedEvents(t, database, issue, 3, 0)
	// The read the commit's notification woke, which would read ahead were a mark subscription to
	// stand, has run once a read reports the commit above the horizon it read through.
	awaitRelayReadBelow(t, served.eventRelay, reads, committed, events.GapUnproven)
	if got := counterValue(t, registry, listRowsReadAheadMetric); got != 0 {
		t.Fatalf("a relay with no mark subscriber read %d rows ahead", got)
	}

	log := newMarkLog(subscribeMarksOn(t, served.eventRelay))
	marked := seedEvents(t, database, issue, 1, 0)
	log.awaitAhead(t, marked, "committed once a mark subscription stands")
	if got := counterValue(t, registry, listRowsReadAheadMetric); got == 0 {
		t.Fatal("the relay read nothing ahead once a mark subscription stood: the test proves nothing")
	}
	release()
}

// eventHoldStateOf is GET /api/v1/live/_test/event-holds/{name}'s answer.
func eventHoldStateOf(t *testing.T, handler http.Handler, name string) eventHoldState {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/live/_test/event-holds/"+name, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET the event hold %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	return decodeBody[eventHoldState](t, response)
}

// The event-hold hook parks the first write whose appended event it names in its transaction, just
// after its event row is inserted: an ask's open and an issue's retitle each park there, with
// their transaction open in pg_locks of the test's own database and their event not yet visible,
// while a write of another issue commits; and each commits once its hold is released, by its own
// DELETE, by the release of every hold, or by the server's shutdown.
func TestTheHoldHookHoldsAWriteOpenAfterItsAppendUntilItsRelease(t *testing.T) {
	t.Parallel()
	writes := map[string]struct {
		eventType string
		write     func(t *testing.T, handler http.Handler, issue string) *httptest.ResponseRecorder
		status    int
	}{
		"an ask's open": {"ask.opened", func(t *testing.T, handler http.Handler, issue string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Held?"}, "alice")
		}, http.StatusCreated},
		"an issue's retitle": {"issue.updated", func(t *testing.T, handler http.Handler, issue string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"title": "Held title"}, "alice")
		}, http.StatusOK},
	}
	ends := map[string]func(t *testing.T, handler http.Handler, shutdown context.CancelFunc){
		"its release": func(t *testing.T, handler http.Handler, _ context.CancelFunc) {
			response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/live/_test/event-holds/held", nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("DELETE the event hold: status=%d body=%s", response.Code, response.Body.String())
			}
			if state := decodeBody[eventHoldState](t, response); state != (eventHoldState{Armed: true, Parked: true}) {
				t.Errorf("the release answered %+v, want the hold armed with a write parked", state)
			}
		},
		"the reset": func(t *testing.T, handler http.Handler, _ context.CancelFunc) {
			if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/live/_test/event-holds", nil, "alice"); response.Code != http.StatusOK {
				t.Fatalf("DELETE every event hold: status=%d body=%s", response.Code, response.Body.String())
			}
		},
		"the shutdown": func(_ *testing.T, _ http.Handler, shutdown context.CancelFunc) { shutdown() },
	}
	for writeName, write := range writes {
		for endName, end := range ends {
			t.Run(writeName+", ended by "+endName, func(t *testing.T) {
				t.Parallel()
				lifetime, shutdown := context.WithCancel(t.Context())
				handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{testHooks: true, lifetime: lifetime})
				issue := createPlainIssue(t, handler, "TEST")
				other := createPlainIssue(t, handler, "OTHER")
				committed := func() int {
					t.Helper()
					var count int
					if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = $2`, issue, write.eventType).Scan(&count); err != nil {
						t.Fatalf("count the %s events of %s: %v", write.eventType, issue, err)
					}
					return count
				}
				before := committed()

				if response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/live/_test/event-holds/held", map[string]string{"type": write.eventType, "issue": issue}, "alice"); response.Code != http.StatusOK {
					t.Fatalf("PUT the event hold: status=%d body=%s", response.Code, response.Body.String())
				}
				if state := eventHoldStateOf(t, handler, "held"); state != (eventHoldState{Armed: true}) {
					t.Fatalf("the armed hold reads %+v, want armed with nothing parked", state)
				}
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() { done <- write.write(t, handler, issue) }()
				testwait.Until(t, "the write to park at the hold (the hold's state)", func() (eventHoldState, bool) {
					state := eventHoldStateOf(t, handler, "held")
					return state, state.Parked
				})

				var open int
				if err := database.Pool.QueryRow(t.Context(), `
					select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
					where l.granted and l.pid <> pg_backend_pid() and a.state = 'idle in transaction'
						and l.database = (select oid from pg_database where datname = current_database())
						and l.relation = 'public.events'::regclass and l.mode = 'RowExclusiveLock'
				`).Scan(&open); err != nil {
					t.Fatalf("read the open event writes of the test's database: %v", err)
				}
				if open == 0 {
					t.Errorf("no transaction of the test's database holds its event insert open while the write is parked")
				}
				if got := committed(); got != before {
					t.Errorf("the parked write's %s event is visible (%d, want %d) before its release", write.eventType, got, before)
				}
				renameIssue(t, handler, other, "Renamed while the other issue's write is parked")
				select {
				case response := <-done:
					t.Fatalf("the parked write answered %d before its release: %s", response.Code, response.Body.String())
				default:
				}

				end(t, handler, shutdown)
				response := testwait.Receive(t, "the held write's answer once "+endName+" released it", done)
				if response.Code != write.status {
					t.Fatalf("the held write answered %d once released, want %d: %s", response.Code, write.status, response.Body.String())
				}
				if got := committed(); got != before+1 {
					t.Errorf("the held write's %s events = %d once released, want %d", write.eventType, got, before+1)
				}
				if endName != "the shutdown" {
					if state := eventHoldStateOf(t, handler, "held"); state != (eventHoldState{}) {
						t.Errorf("the released hold reads %+v, want neither armed nor parked", state)
					}
				}
			})
		}
	}
}
