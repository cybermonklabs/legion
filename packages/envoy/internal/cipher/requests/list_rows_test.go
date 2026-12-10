// packages/envoy/internal/cipher/requests/list_rows_test.go
// A question a row asked before a project hid it is still asked once for the list; a row waiting
// on another row's question holds none of the list's question slots, and the list asks at most
// MaySeeAtOnce questions at once; a list reads at most listRowsAtOnce rows at once; a read that
// panics fails its row closed while the list goes on; and once a list's clock has ended its memo
// asks Dispatch nothing more.
package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The projects of these rows: HIDE is private and lists nobody they read as, SHARED is public,
// and BOOM is the project a read panics on.
const (
	hidingProject = "HIDE"
	sharedProject = "SHARED"
	boomProject   = "BOOM"
)

// hiddenMidQuestion is a projectaccess.Access that answers HIDE as a private project the reader is
// not on only once a question about SHARED has arrived, and holds each question about SHARED until
// release is closed; either question ends with its caller's context, answering its error. asked
// counts the questions by project.
type hiddenMidQuestion struct {
	sharedArrived chan struct{}
	arrivedOnce   sync.Once
	release       chan struct{}
	mu            sync.Mutex
	asked         map[string]int
}

func (h *hiddenMidQuestion) Access(ctx context.Context, project, _ string) (projectaccess.Answer, error) {
	h.mu.Lock()
	h.asked[project]++
	h.mu.Unlock()
	switch project {
	case hidingProject:
		select {
		case <-h.sharedArrived:
		case <-ctx.Done():
			return projectaccess.Answer{}, ctx.Err()
		}
		return projectaccess.Answer{Project: project, Visibility: projectaccess.VisibilityPrivate, AskedAt: time.Now()}, nil
	case sharedProject:
		h.arrivedOnce.Do(func() { close(h.sharedArrived) })
		select {
		case <-h.release:
			return projectaccess.Answer{Project: project, Visibility: projectaccess.VisibilityPublic, Visible: true, AskedAt: time.Now()}, nil
		case <-ctx.Done():
			return projectaccess.Answer{}, ctx.Err()
		}
	}
	return projectaccess.Answer{}, fmt.Errorf("the stand-in holds no project %s", project)
}

func (h *hiddenMidQuestion) MemberKind(context.Context, string) (string, error) {
	return projectaccess.MemberFull, nil
}

func (h *hiddenMidQuestion) States(context.Context, []string) (map[string]projectaccess.Answer, error) {
	return nil, errors.New("the stand-in answers no state question")
}

// TestAQuestionAHiddenRowAskedIsAskedOnceForTheList: two rows of one list, one memo, name SHARED,
// and the first also names HIDE, which hides it from the reader. The first row asks both at once,
// so it is the one asking SHARED, and Dispatch answers HIDE only once that question has arrived:
// HIDE hides the row while SHARED is in flight, and maySee ends the row's context. The second row
// then reads SHARED. The question runs on the list's clock, not the first row's context, so it goes
// on, and the second row takes its answer: Dispatch is asked about SHARED once, and the second row
// is shown. On the first row's context the question ends with that row, and the second row asks it
// again. Every wait here ends with the list's clock, so a maySee that asks its projects one after
// another, HIDE first, fails here rather than holding the test: it never asks SHARED while HIDE waits.
func TestAQuestionAHiddenRowAskedIsAskedOnceForTheList(t *testing.T) {
	t.Parallel()
	dispatch := &hiddenMidQuestion{sharedArrived: make(chan struct{}), release: make(chan struct{}), asked: map[string]int{}}
	m := &Machine{Projects: dispatch}
	clock, cancel := context.WithTimeout(t.Context(), listOwnRowsBound)
	defer cancel()
	list := withAccessMemo(clock)
	type seen struct {
		shown bool
		err   error
	}
	hidden := make(chan seen, 1)
	go func() {
		shown, _, err := m.maySee(list, outsider, nil, hidingProject+"-1 and "+sharedProject+"-1: rotate the deploy key")
		hidden <- seen{shown, err}
	}()
	select {
	case <-dispatch.sharedArrived:
	case <-clock.Done():
		t.Fatal("the row naming HIDE and SHARED did not ask about SHARED before the list's clock ended: it must ask both at once")
	}
	other := make(chan seen, 1)
	go func() {
		shown, _, err := m.maySee(list, outsider, nil, sharedProject+"-2: rotate the wiki key")
		other <- seen{shown, err}
	}()
	if got := <-hidden; got.shown || got.err != nil {
		t.Fatalf("maySee(the row naming HIDE and SHARED) = %v, %v; want false, nil: HIDE hides it", got.shown, got.err)
	}
	close(dispatch.release)
	if got := <-other; !got.shown || got.err != nil {
		t.Errorf("maySee(the row naming SHARED) = %v, %v; want true, nil", got.shown, got.err)
	}
	dispatch.mu.Lock()
	defer dispatch.mu.Unlock()
	if dispatch.asked[hidingProject] != 1 {
		t.Fatalf("Dispatch was asked about HIDE %d times; want once: the test is blind", dispatch.asked[hidingProject])
	}
	if n := dispatch.asked[sharedProject]; n != 1 {
		t.Errorf("Dispatch was asked about SHARED %d times; want once for the list, though the row that asked it first was hidden while it was in flight", n)
	}
}

// listUnderTest is one of the two lists a reader's rows are read on: signed makes a pod of its own
// (runtime) whose rows land on the list and signs it a request object with reason, and create
// makes that object's row and answers its id, or why it made none (row does both); read answers
// the ids outsider's list answers, or the list's error, and listed the same ids, failing t on an
// error; key is the attribute a rowUnansweredMessage line names a row under. create and read call
// no method of t, so they may run off the test goroutine.
type listUnderTest struct {
	name   string
	signed func(t *testing.T, m *Machine, runtime, reason string) (pod, object string)
	create func(ctx context.Context, m *Machine, pod, object string) (string, error)
	read   func(ctx context.Context, m *Machine) ([]string, error)
	key    string
}

// row makes one row on l from a pod of its own (runtime) with reason, and answers its id.
func (l listUnderTest) row(t *testing.T, m *Machine, runtime, reason string) string {
	t.Helper()
	pod, object := l.signed(t, m, runtime, reason)
	id, err := l.create(t.Context(), m, pod, object)
	if err != nil {
		t.Fatalf("the row whose reason is %q: %v", reason, err)
	}
	return id
}

// listed is the ids outsider's list on l answers, read on t's context, and fails t when the list
// answers an error.
func (l listUnderTest) listed(t *testing.T, m *Machine) []string {
	t.Helper()
	ids, err := l.read(t.Context(), m)
	if err != nil {
		t.Fatalf("%s of %s: %v", l.name, outsider, err)
	}
	return ids
}

// pendingList is the pending list, whose rows are requests of pods that name no person
// (everyonesPod).
var pendingList = listUnderTest{
	name: "the pending list",
	signed: func(t *testing.T, m *Machine, runtime, reason string) (string, string) {
		t.Helper()
		pod, key := everyonesPod(t, m, runtime, "")
		return pod, signRequest(t, m, key, reason, "SHARED_KEY")
	},
	create: func(ctx context.Context, m *Machine, pod, object string) (string, error) {
		req, err := m.Create(ctx, pod, object, "")
		if err != nil || req.RecordID == nil {
			return "", fmt.Errorf("Create(SHARED_KEY) = %+v, %v; want it pending", req, err)
		}
		return *req.RecordID, nil
	},
	read: func(ctx context.Context, m *Machine) ([]string, error) {
		pending, err := m.PendingForApprover(ctx, outsider, PendingStates{})
		ids := make([]string, 0, len(pending))
		for _, p := range pending {
			ids = append(ids, p.RecordID)
		}
		return ids, err
	},
	key: "record",
}

// grantList is the grant list, whose rows name a group that lists outsider. A group
// relationship selects each grant without bypassing its project-visibility read.
var grantList = listUnderTest{
	name: "the grant list",
	signed: func(t *testing.T, m *Machine, runtime, reason string) (string, string) {
		t.Helper()
		if m.Groups == nil {
			retag(t, m, policytest.Secret("LIST_KEY", approversForm, policy.TierHuman, "list-v1"))
			withGroupApprovers(t, m, fixtureOperator, outsider, insider)
		}
		pod, key := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, runtime)
		return pod, signRequest(t, m, key, reason, "LIST_KEY")
	},
	create: func(ctx context.Context, m *Machine, pod, object string) (string, error) {
		req, err := m.Create(ctx, pod, object, "")
		if err != nil || req.RecordID == nil {
			return "", fmt.Errorf("Create(LIST_KEY) = %+v, %v; want a pending group request", req, err)
		}
		decision, err := m.ApplyDecision(ctx, *req.RecordID, true, fixtureOperator)
		return decision.GrantID, err
	},
	read: func(ctx context.Context, m *Machine) ([]string, error) {
		grants, err := m.GrantsForApprover(ctx, outsider)
		ids := make([]string, 0, len(grants))
		for _, g := range grants {
			ids = append(ids, g.GrantID)
		}
		return ids, err
	},
	key: "grant",
}

var listsUnderTest = []listUnderTest{pendingList, grantList}

// stalledRowsFirst makes, on list, one row whose reason names TEAM-1 and then stalled rows whose
// reasons name SLOW-1, newer and so read first. The stalled rows' pods and request objects are
// made on the test goroutine, and their rows at most 8 at once. It wraps m's client of Dispatch,
// which the caller's fixture made fresh (newProjectBroker), in a stand-in that holds every
// question about SLOW until the question's context ends (stallFor with no hold), and answers the
// stand-in, the TEAM row's id and the stalled rows' ids. The rows' creates leave that client no
// answer for outsider, whose list is read: their pods name no person (restrictedPerson asks
// nothing), their secrets carry no project tag (collectProjectFacts asks nothing), and a grant
// list row's approval asks as its decider, fixtureOperator, whose answers the client keys apart
// from outsider's (by project and person), so the list's first question about TEAM or SLOW is its
// own.
func stalledRowsFirst(t *testing.T, m *Machine, list listUnderTest, stalled int) (*stallFor, string, []string) {
	t.Helper()
	team := list.row(t, m, "rows-team", teamProject+"-1: rotate the deploy key")
	pods, objects := make([]string, stalled), make([]string, stalled)
	for i := range stalled {
		pods[i], objects[i] = list.signed(t, m, fmt.Sprintf("rows-slow-%d", i), stalledProject+"-1: rotate the slow key")
	}
	ctx := t.Context()
	slow := make([]string, stalled)
	var creating errgroup.Group
	creating.SetLimit(8)
	for i := range stalled {
		creating.Go(func() (err error) {
			slow[i], err = list.create(ctx, m, pods[i], objects[i])
			return err
		})
	}
	if err := creating.Wait(); err != nil {
		t.Fatalf("a row whose reason names SLOW-1: %v", err)
	}
	stall := &stallFor{inner: m.Projects, project: stalledProject, hold: 0, arrived: make(chan struct{}, 1)}
	m.Projects = stall
	return stall, team, slow
}

// rowEvent is one report of a list's row seams: row's read waited for one of the list's
// listRowsAtOnce places (Machine.testRowWaits), or, where read is set, it ended, with listed and
// err its verdict (Machine.testRowRead).
type rowEvent struct {
	row    string
	read   bool
	listed bool
	err    error
}

// rowEvents sets m's row seams to add each of their reports to the stream it answers. The seams
// run on the list's goroutines, and Add never waits on the test, so no report is lost.
func rowEvents(m *Machine) *testwait.Stream[rowEvent] {
	events := &testwait.Stream[rowEvent]{}
	m.testRowWaits = func(_, row string) { events.Add(rowEvent{row: row}) }
	m.testRowRead = func(_, row string, listed bool, err error) {
		events.Add(rowEvent{row: row, read: true, listed: listed, err: err})
	}
	return events
}

// awaitReads waits through testwait.Next until each of rows has reported on events that its read
// has ended, passing over every other report.
func awaitReads(t *testing.T, events *testwait.Stream[rowEvent], rows ...string) {
	t.Helper()
	unread := map[string]bool{}
	for _, row := range rows {
		unread[row] = true
	}
	what := fmt.Sprintf("the read of each of %v to end", rows)
	for len(unread) > 0 {
		e := testwait.Next(t, what, events, func(e rowEvent) bool { return e.read && unread[e.row] })
		delete(unread, e.row)
	}
}

// readPastOwnRowsClock reads list on m, whose questions about SLOW stall holds, with the machine's
// clock on a clocktest.Fake of its own and the rows' seams reporting on a stream (rowEvents). The
// read runs on a goroutine of its own (onItsOwn); once SLOW's question has reached Dispatch
// (stall.arrived) and until, given that stream, has returned, the test moves the fake past the
// list's clock for its reader's own rows (listOwnRowsBound) as passBound does. It answers the ids
// the list then answers, and fails t when the list answers an error. until runs on the test
// goroutine, as every check does.
func readPastOwnRowsClock(t *testing.T, m *Machine, list listUnderTest, stall *stallFor, until func(events *testwait.Stream[rowEvent])) []string {
	t.Helper()
	fake := clocktest.New(time.Now())
	m.Clock = fake
	events := rowEvents(m)
	ctx := t.Context()
	at := fake.Now().Add(listOwnRowsBound)
	answered := onItsOwn(func() ([]string, error) { return list.read(ctx, m) })
	testwait.Receive(t, "the question about SLOW to reach Dispatch", stall.arrived)
	until(events)
	got := passBound(t, fake, "the list's clock for its reader's own rows", at, answered)
	if got.err != nil {
		t.Fatalf("%s of %s: %v", list.name, outsider, got.err)
	}
	return got.value
}

// requireOwnRowsClockInsideListWindow fails t unless the list's clock for its reader's own rows
// (listOwnRowsBound) ends at least 500 ms inside the time Dispatch gives a list
// (dispatchListWindow).
func requireOwnRowsClockInsideListWindow(t *testing.T) {
	t.Helper()
	if listOwnRowsBound > dispatchListWindow-500*time.Millisecond {
		t.Fatalf("listOwnRowsBound is %s; want at most %s, inside the %s Dispatch gives a list", listOwnRowsBound, dispatchListWindow-500*time.Millisecond, dispatchListWindow)
	}
}

// TestRowsWaitingOnAStalledProjectHoldNoQuestionSlot: 20 rows whose reasons name SLOW, which
// Dispatch does not answer, are read first, and after them one row whose reason names TEAM,
// public. The list asks SLOW once, and the rows that wait on that question hold none of the
// list's MaySeeAtOnce question slots, so the TEAM row's question takes one and is answered while
// SLOW's still waits: the TEAM row's read ends (the rows' seam, testRowRead) before the list's
// clock for its reader's own rows, which runs on a clocktest.Fake, is moved past its end, and
// that clock ends inside the time Dispatch gives a list, as the constants say. The TEAM row is
// listed and every SLOW row is left off. The list reads its rows at once, so the order in which
// they reach the memo is not fixed, and this row cannot tell on its own whether a waiting row holds
// a slot: TestARowWaitingOnAnotherRowsQuestionHoldsNoSlot does, on the memo itself.
func TestRowsWaitingOnAStalledProjectHoldNoQuestionSlot(t *testing.T) {
	t.Parallel()
	requireOwnRowsClockInsideListWindow(t)
	for _, c := range listsUnderTest {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			stall, team, slow := stalledRowsFirst(t, m, c, 20)
			listed := readPastOwnRowsClock(t, m, c, stall, func(events *testwait.Stream[rowEvent]) { awaitReads(t, events, team) })
			t.Logf("the list answered %d rows", len(listed))

			if n := stall.stalled.Load(); n != 1 {
				t.Errorf("the list asked Dispatch about SLOW %d times; want once, however many rows name it", n)
			}
			if !slices.Contains(listed, team) {
				t.Errorf("the list leaves off the row naming TEAM-1, %s; want it listed: the rows waiting on SLOW hold no question slot", team)
			}
			for _, id := range slow {
				if slices.Contains(listed, id) {
					t.Errorf("the list holds the row naming SLOW-1, %s; want it left off, since Dispatch never answered for it", id)
				}
			}
		})
	}
}

// publicAnswers is a projectaccess.Access that answers every access question as a public project
// the reader may see, asked now, and once its caller's context has ended answers that context's
// error, as the client does for a question its cache does not hold.
type publicAnswers struct{}

func (publicAnswers) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	if err := ctx.Err(); err != nil {
		return projectaccess.Answer{}, err
	}
	return projectaccess.Answer{Project: project, Person: person, Visibility: projectaccess.VisibilityPublic, Visible: true, AskedAt: time.Now()}, nil
}

func (publicAnswers) MemberKind(context.Context, string) (string, error) {
	return projectaccess.MemberFull, nil
}

func (publicAnswers) States(context.Context, []string) (map[string]projectaccess.Answer, error) {
	return nil, errors.New("the stand-in answers no state question")
}

// listMemo is the memo withAccessMemo put on list, and fails the test when there is none, as a
// withAccessMemo that answers its context unchanged would leave it: the test then fails with a
// message rather than panicking on a nil memo.
func listMemo(t *testing.T, list context.Context) *accessMemo {
	t.Helper()
	memo, ok := list.Value(accessMemoKey{}).(*accessMemo)
	if !ok || memo == nil {
		t.Fatal("withAccessMemo put no memo on the list's context: a list's rows share no question")
	}
	return memo
}

// TestARowWaitingOnAnotherRowsQuestionHoldsNoSlot: on one list's memo, under its 3 s clock, 20
// rows name SLOW, which Dispatch holds until the clock ends. The first row asks it, in one of the
// list's MaySeeAtOnce (16) slots, and the others wait on its question. Once the question has
// reached Dispatch (stallFor's arrived) and 15 rows wait on it (the memo's joined hook), a row
// naming TEAM asks: a waiting row holds no slot, so TEAM's question takes one of the 15 left and
// the row is shown at once. SLOW is asked once: the count is read while the question is still in
// flight, before the clock ends, when no waiting row can ask it again. Were a waiting row to take a
// slot, the 15 would hold every slot the question leaves, TEAM's question could take none before
// the clock ran out, and the row would be ErrProjectAccessUnavailable.
func TestARowWaitingOnAnotherRowsQuestionHoldsNoSlot(t *testing.T) {
	t.Parallel()
	stall := &stallFor{inner: publicAnswers{}, project: stalledProject, hold: time.Hour, arrived: make(chan struct{}, 1)}
	m := &Machine{Projects: stall}
	clock, cancel := context.WithTimeout(t.Context(), listOwnRowsBound)
	defer cancel()
	list := withAccessMemo(clock)
	// The hook drops a signal it has no room for rather than block: once the clock ends, the rows
	// that find the question cut short each join again as they ask afresh, more often than any
	// buffer counts, and a blocked hook would hold its row, and this test, for good.
	joined := make(chan struct{}, 32)
	listMemo(t, list).joined = func() {
		select {
		case joined <- struct{}{}:
		default:
		}
	}
	var slow sync.WaitGroup
	for range 20 {
		slow.Go(func() { _, _, _ = m.maySee(list, outsider, nil, stalledProject+"-1: rotate the slow key") })
	}
	select {
	case <-stall.arrived:
	case <-clock.Done():
		t.Fatal("the question about SLOW did not reach Dispatch before the list's clock ended")
	}
	for range MaySeeAtOnce - 1 {
		select {
		case <-joined:
		case <-clock.Done():
			t.Fatal("15 rows did not wait on SLOW's question before the list's clock ended")
		}
	}

	shown, _, err := m.maySee(list, outsider, nil, teamProject+"-1: rotate the deploy key")
	asked := stall.stalled.Load()
	cancel()
	slow.Wait()

	if !shown || err != nil {
		t.Errorf("maySee(the row naming TEAM-1) while 15 rows wait on SLOW = %v, %v; want true, nil: a waiting row holds no slot", shown, err)
	}
	if asked != 1 {
		t.Errorf("Dispatch was asked about SLOW %d times; want once, however many rows name it", asked)
	}
}

// liveCalls is a projectaccess.Access that counts the access questions it is asked on a context
// still live when they arrive, the ones a client would send to Dispatch, and passes each to inner.
type liveCalls struct {
	inner projectaccess.Access
	live  atomic.Int32
}

func (l *liveCalls) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	if ctx.Err() == nil {
		l.live.Add(1)
	}
	return l.inner.Access(ctx, project, person)
}

func (l *liveCalls) MemberKind(ctx context.Context, person string) (string, error) {
	return l.inner.MemberKind(ctx, person)
}

func (l *liveCalls) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	return l.inner.States(ctx, projects)
}

// TestNoQuestionIsAskedOnceTheListsClockHasEnded: once a list's clock has ended, its memo asks
// Dispatch nothing more, even for a read whose own context still reads as live, as a row's does
// for a moment while the clock's end reaches the contexts derived from it one after another. SLOW's
// question reaches Dispatch on the list's clock; the clock ends and cuts it short. Then, on a
// context the clock does not end, a row naming SLOW finds the question cut, and a row naming 16
// projects the memo never held asks each: no question reaches Dispatch on a live context, and both
// rows are ErrProjectAccessUnavailable. Were a question started after the clock's end, it would
// reach Dispatch unless onList's cancel, which runs on a goroutine of its own, ended it first, a
// race each of the 17 questions runs. Dispatch holds SLOW for the length of a list's clock, so a
// read that wrongly asks it on a live context fails here rather than holding the test.
func TestNoQuestionIsAskedOnceTheListsClockHasEnded(t *testing.T) {
	t.Parallel()
	stall := &stallFor{inner: publicAnswers{}, project: stalledProject, hold: listOwnRowsBound, arrived: make(chan struct{}, 1)}
	dispatch := &liveCalls{inner: stall}
	m := &Machine{Projects: dispatch}
	clock, cancel := context.WithCancel(t.Context())
	list := withAccessMemo(clock)
	memo := listMemo(t, list)
	first := make(chan struct{})
	go func() {
		defer close(first)
		_, _, _ = m.maySee(list, outsider, nil, stalledProject+"-1: rotate the slow key")
	}()
	<-stall.arrived
	cancel()
	<-first
	memo.mu.Lock()
	cutShort := memo.entries[accessMemoQuestion{project: stalledProject, person: outsider}]
	memo.mu.Unlock()
	if cutShort == nil {
		t.Fatal("the memo holds no question about SLOW: the test is blind")
	}
	<-cutShort.done
	if !cutShort.cut {
		t.Fatalf("SLOW's question ended with %v and was not cut short by the clock: the test is blind", cutShort.err)
	}
	before := dispatch.live.Load()
	if before != 1 {
		t.Fatalf("Dispatch was asked %d questions on a live context before the clock ended; want 1, SLOW's: the test is blind", before)
	}

	live := context.WithValue(context.Background(), accessMemoKey{}, memo)
	keys := make([]string, 16)
	for i := range keys {
		keys[i] = fmt.Sprintf("E%c-1", 'A'+rune(i))
	}
	for _, reason := range []string{stalledProject + "-1: rotate the slow key", strings.Join(keys, " ")} {
		if shown, _, err := m.maySee(live, outsider, nil, reason); shown || !errors.Is(err, ErrProjectAccessUnavailable) {
			t.Errorf("maySee(%q) once the list's clock has ended = %v, %v; want false, ErrProjectAccessUnavailable", reason, shown, err)
		}
	}
	if asked := dispatch.live.Load() - before; asked != 0 {
		t.Errorf("Dispatch was asked %d questions on a live context once the list's clock had ended; want none", asked)
	}
}

// TestAListReadsAtMostSixtyFourRowsAtOnce: a list reads at most listRowsAtOnce (64) rows at once,
// and a row waiting on a project Dispatch does not answer keeps its place until the list's clock
// runs out. The list runs on a clocktest.Fake, and the rows' seams (testRowWaits, testRowRead) say
// when the row naming TEAM waits for a place and when its read ends. With 63 rows naming SLOW read
// first, the TEAM row after them is read before the clock runs out, and listed; in the pending
// list it may wait first while the list's reads of the rows that name another person hold a
// place. With 64, its first report is a wait, and it starts only once the test has moved the clock
// past its end, when its question can no longer be asked, so it is left off and logged with the
// SLOW rows: the threshold listRowsAtOnce's doc states. With no bound on the rows read at once,
// the TEAM row is read beside the 64, and its first report is its read.
func TestAListReadsAtMostSixtyFourRowsAtOnce(t *testing.T) {
	t.Parallel()
	for _, c := range listsUnderTest {
		for _, k := range []struct {
			stalled int
			listed  bool
		}{
			{listRowsAtOnce - 1, true},
			{listRowsAtOnce, false},
		} {
			t.Run(fmt.Sprintf("%s, %d rows naming SLOW read first", c.name, k.stalled), func(t *testing.T) {
				m, _ := newProjectBroker(t, proxyrules.Rules{}, publicTeam)
				stall, team, slow := stalledRowsFirst(t, m, c, k.stalled)
				capture := captureRecords(m)
				listed := readPastOwnRowsClock(t, m, c, stall, func(events *testwait.Stream[rowEvent]) {
					if k.listed {
						awaitReads(t, events, team)
						return
					}
					first := testwait.Next(t, "the TEAM row's first report: its wait for one of the list's places", events, func(e rowEvent) bool { return e.row == team })
					if first.read {
						t.Fatalf("the list read the TEAM row, %s, (listed %v, %v) beside %d rows waiting on SLOW; want it to wait for one of the list's %d places until the list's clock runs out", team, first.listed, first.err, k.stalled, listRowsAtOnce)
					}
				})

				if stall.stalled.Load() == 0 {
					t.Fatal("the list asked Dispatch nothing about SLOW, so nothing stalled: the test is blind")
				}
				for _, id := range slow {
					if slices.Contains(listed, id) {
						t.Fatalf("the list holds the row naming SLOW-1, %s; want it left off", id)
					}
				}
				if got := slices.Contains(listed, team); got != k.listed {
					t.Errorf("after %d rows naming SLOW, the list lists the row naming TEAM-1: %v; want %v", k.stalled, got, k.listed)
				}
				var logged bool
				for _, line := range linesOf(capture, rowUnansweredMessage) {
					logged = logged || line[c.key] == team
				}
				if logged == k.listed {
					t.Errorf("a %q line names the TEAM row %s: %v; want %v", rowUnansweredMessage, team, logged, !k.listed)
				}
			})
		}
	}
}

// questionGate is a projectaccess.Access that holds each access question at a gate until the test
// releases the wave it is held in (releaseWave), and then passes it to inner, so the questions a
// list asks together stay held together for as long as the test needs, with no real duration.
// questions are the projects the list's rows name. The gate keeps only what it owns: the
// questions it holds, the ones it released that have not answered yet, the projects whose
// questions have answered, and whether the list has answered (listAnswered). It keeps no count of
// the most questions held at once: that is fanOutLog's, which wraps the gate. Each question
// carries its list's memo, which the gate reads from the context value withAccessMemo put on the
// list (accessMemoKey), as listMemo does, so a wave can tell that it holds every slot the memo
// has taken; listMemo itself fails its t, and a question runs off the test goroutine. A question
// whose context ends while it is held, at the list's clock or once its caller goes away, leaves
// the gate and answers that context's error; one that arrives on a context already ended is
// answered its error at once and not held, as stallFor does.
type questionGate struct {
	inner     projectaccess.Access
	questions []string

	mu   sync.Mutex
	memo *accessMemo
	// held counts the questions at the gate in the current wave, and heldFor the same by project;
	// open is closed when that wave is released.
	held     int
	heldFor  map[string]int
	open     chan struct{}
	inFlight int
	answered map[string]bool
	listed   bool
	// changed is closed by the next change of what the gate holds or knows (changedLocked); nil
	// until releaseWave reads it, and cleared by the change that closes it.
	changed chan struct{}
}

// newQuestionGate is a gate with no question held, passing each it releases to inner, for a list
// whose rows name questions.
func newQuestionGate(inner projectaccess.Access, questions []string) *questionGate {
	return &questionGate{inner: inner, questions: questions, heldFor: map[string]int{}, open: make(chan struct{}), answered: map[string]bool{}}
}

func (g *questionGate) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	if err := ctx.Err(); err != nil {
		return projectaccess.Answer{}, err
	}
	memo, _ := ctx.Value(accessMemoKey{}).(*accessMemo)
	g.mu.Lock()
	if g.memo == nil {
		g.memo = memo
	}
	open := g.open
	g.held++
	g.heldFor[project]++
	g.changedLocked()
	g.mu.Unlock()
	select {
	case <-open:
	case <-ctx.Done():
		if g.leave(open, project) {
			return projectaccess.Answer{}, ctx.Err()
		}
	}
	answer, err := g.inner.Access(ctx, project, person)
	g.mu.Lock()
	g.inFlight--
	g.answered[project] = true
	g.changedLocked()
	g.mu.Unlock()
	return answer, err
}

// leave takes a question about project whose context ended off the wave open, and reports whether
// it did: a wave released beside the end has already counted the question in flight, and the
// question then goes on to inner, which answers its ended context's error.
func (g *questionGate) leave(open chan struct{}, project string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-open:
		return false
	default:
	}
	g.held--
	if g.heldFor[project]--; g.heldFor[project] == 0 {
		delete(g.heldFor, project)
	}
	g.changedLocked()
	return true
}

func (g *questionGate) MemberKind(ctx context.Context, person string) (string, error) {
	return g.inner.MemberKind(ctx, person)
}

func (g *questionGate) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	return g.inner.States(ctx, projects)
}

// listAnswered records that the list has answered, which ends the test's wait for a wave.
func (g *questionGate) listAnswered() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.listed = true
	g.changedLocked()
}

// changedLocked wakes the wait that reads the gate (releaseWave), if one waits.
func (g *questionGate) changedLocked() {
	if g.changed != nil {
		close(g.changed)
		g.changed = nil
	}
}

// gateWave is what the test waits for at the gate (releaseWave).
const gateWave = "MaySeeAtOnce questions held at the gate with every slot the list's memo has taken held there and its semaphore full, every question not yet answered held there, or the list's answer"

// gateReading is one reading of the gate (releaseWave): the questions it holds and the ones it
// released that have not answered, how many projects' questions have answered of the list's
// questions, the slots the list's memo has taken of its slots, and whether the list has answered.
type gateReading struct {
	held, inFlight      int
	answered, questions int
	slotsTaken, slots   int
	listAnswered        bool
}

// releaseWave is the reading testwait.UntilChanged waits on: under one hold of the gate's lock it
// reads the gate and, where the wave holds, releases it, so no question arrives between the
// reading and the release. The wave holds once at least MaySeeAtOnce questions are held, the
// list's memo has taken every one of its slots, and no slot is taken by a question that is not
// held, since a held question holds the slot accessMemo.start took before it asked; or once some
// question is held, none is in flight, and every one of the list's questions not yet answered is
// held. Either holds until the test releases it, since a held question takes no slot back. A list
// with no cap fills no semaphore, so every question it asks reaches the gate before any is
// released; a list whose cap is below MaySeeAtOnce holds too few for the first and leaves the
// rest waiting for a slot rather than at the gate, so the wait fails naming its last reading. The
// reading holds, releasing nothing, once the list has answered. The change channel is taken under
// the same hold as the reading.
func (g *questionGate) releaseWave() (gateReading, bool, <-chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	r := gateReading{held: g.held, inFlight: g.inFlight, answered: len(g.answered), questions: len(g.questions), listAnswered: g.listed}
	if g.memo != nil {
		r.slotsTaken, r.slots = len(g.memo.slots), cap(g.memo.slots)
	}
	if r.listAnswered {
		return r, true, nil
	}
	full := g.memo != nil && g.held >= MaySeeAtOnce && r.slotsTaken == r.slots && g.held >= r.slotsTaken
	if full || g.everyUnansweredHeldLocked() {
		close(g.open)
		g.open = make(chan struct{})
		g.inFlight += g.held
		g.held = 0
		clear(g.heldFor)
		return r, true, nil
	}
	if g.changed == nil {
		g.changed = make(chan struct{})
	}
	return r, false, g.changed
}

// everyUnansweredHeldLocked reports whether some question is held, none is in flight, and each of
// the list's questions not yet answered is held.
func (g *questionGate) everyUnansweredHeldLocked() bool {
	if g.held == 0 || g.inFlight > 0 {
		return false
	}
	for _, project := range g.questions {
		if !g.answered[project] && g.heldFor[project] == 0 {
			return false
		}
	}
	return true
}

// TestTheQuestionsAListAsksAtOnceNeverExceedTheCap: 24 rows, each whose reason names 4 projects of
// its own, 96 questions, are read on one list. The list asks each once, and never more than
// MaySeeAtOnce at once, though its rows' reads would ask all 96 together; it asks MaySeeAtOnce at
// once, so the count sees questions held together. Each project is one Dispatch does not hold,
// which hides nothing, so every row is listed. The questions are held at a gate the test releases
// in waves (questionGate), with no real duration: a wave goes once MaySeeAtOnce are held with
// every slot the list's memo has taken held there and its semaphore full, or once every question
// not yet answered is held. So the count reaches MaySeeAtOnce by construction, and a list with no
// cap brings every question to the gate before any goes, on every schedule. The machine's clock
// is a clocktest.Fake the test never moves, so the list's own clocks end no wave however long a
// loaded machine takes to gather one; it is set once the rows are made, since Create stamps a
// request's expiry from that clock. fanOutLog's count of the questions held at once is the only
// measure of the peak. Where the questions held stop short of a wave, the wait for it fails
// naming what it last read.
func TestTheQuestionsAListAsksAtOnceNeverExceedTheCap(t *testing.T) {
	t.Parallel()
	const rows, projectsEach = 24, 4
	m, _, _, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	var ids, projects []string
	for r := range rows {
		keys := make([]string, projectsEach)
		for k := range keys {
			keys[k] = fmt.Sprintf("Q%c%c-1", 'A'+rune(r), 'A'+rune(k))
			projects = append(projects, strings.TrimSuffix(keys[k], "-1"))
		}
		ids = append(ids, pendingList.row(t, m, fmt.Sprintf("rows-cap-%d", r), strings.Join(keys, " ")))
	}
	gate := newQuestionGate(projectaccess.New(dispatch.URL, dispatch.Account, nil), projects)
	log := &fanOutLog{inner: gate}
	m.Projects = log
	m.Clock = clocktest.New(time.Now())

	ctx := t.Context()
	answered := onItsOwn(func() ([]string, error) {
		defer gate.listAnswered()
		return pendingList.read(ctx, m)
	})
	for {
		if read := testwait.UntilChanged(t, gateWave, gate.releaseWave); read.listAnswered {
			break
		}
	}
	got := testwait.Receive(t, "the list's answer", answered)
	if got.err != nil {
		t.Fatalf("%s of %s: %v", pendingList.name, outsider, got.err)
	}
	listed := got.value
	t.Logf("the list asked %d questions, at most %d at once", len(log.asked), log.most)

	for _, id := range ids {
		if !slices.Contains(listed, id) {
			t.Errorf("the list leaves off %s; want every row listed, since no project it names hides it", id)
		}
	}
	if len(log.asked) != rows*projectsEach {
		t.Errorf("the list asked %d distinct questions; want %d", len(log.asked), rows*projectsEach)
	}
	for question, n := range log.asked {
		if n != 1 {
			t.Errorf("the list asked %q %d times; want once", question, n)
		}
	}
	if log.most > MaySeeAtOnce {
		t.Errorf("the list held %d questions at once; want at most MaySeeAtOnce (%d)", log.most, MaySeeAtOnce)
	}
	if log.most < MaySeeAtOnce {
		t.Errorf("the list held at most %d questions at once; want MaySeeAtOnce (%d), which 96 questions wanted together reach, or the count is blind", log.most, MaySeeAtOnce)
	}
}

// panicsAbout is a projectaccess.Access that panics on every access question about project, and on
// every state question while states is set; every other question goes to inner.
type panicsAbout struct {
	inner   projectaccess.Access
	project string
	states  bool
}

func (p panicsAbout) Access(ctx context.Context, project, person string) (projectaccess.Answer, error) {
	if project == p.project {
		panic("the stand-in's access question about " + project + " panicked")
	}
	return p.inner.Access(ctx, project, person)
}

func (p panicsAbout) MemberKind(ctx context.Context, person string) (string, error) {
	return p.inner.MemberKind(ctx, person)
}

func (p panicsAbout) States(ctx context.Context, projects []string) (map[string]projectaccess.Answer, error) {
	if p.states {
		panic(fmt.Sprintf("the stand-in's state question about %v panicked", projects))
	}
	return p.inner.States(ctx, projects)
}

// panicLogged reports whether capture holds a readPanickedMessage line at ERROR whose error names
// errReadPanicked and whose stack is written.
func panicLogged(capture *logtest.Recorder) bool {
	for _, line := range linesOf(capture, readPanickedMessage) {
		if line["level"] == "ERROR" && strings.Contains(line["error"], errReadPanicked.Error()) && line["stack"] != "" {
			return true
		}
	}
	return false
}

// TestAReadThatPanicsFailsItsRowClosedAndTheListGoesOn: a panic in a goroutine a read of the person
// rule starts is that read's failure, never the broker's end. A question of a list's memo that
// panics (BOOM, on both lists) leaves off the row naming it, logged as one Dispatch did not answer
// for, and lists the row naming TEAM. A row's own read that panics (the state question its tagged
// secret asks: PRIV_HUMAN pending, and PRIV_KEY granted at once, which every reader's grant list
// reads) leaves off that row and lists the untagged one beside it. A decision's question that
// panics, asked outside any list, is ErrProjectAccessUnavailable. Each panic is logged at ERROR
// with its stack. Unrecovered, each panic ends the test binary.
func TestAReadThatPanicsFailsItsRowClosedAndTheListGoesOn(t *testing.T) {
	t.Parallel()
	for _, c := range listsUnderTest {
		t.Run("a question of "+c.name, func(t *testing.T) {
			m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			team := c.row(t, m, "panic-team", teamProject+"-1: rotate the deploy key")
			boom := c.row(t, m, "panic-boom", boomProject+"-1: rotate the boom key")
			m.Projects = panicsAbout{inner: m.Projects, project: boomProject}
			capture := captureRecords(m)

			listed := c.listed(t, m)

			if !slices.Contains(listed, team) {
				t.Errorf("the list leaves off the row naming TEAM-1, %s; want it listed: the list goes on", team)
			}
			if slices.Contains(listed, boom) {
				t.Errorf("the list holds the row naming BOOM-1, %s; want it left off, failing closed", boom)
			}
			if !panicLogged(capture) {
				t.Errorf("the log holds %v; want an ERROR line of %q with its stack", linesOf(capture, readPanickedMessage), readPanickedMessage)
			}
			var unanswered bool
			for _, line := range linesOf(capture, rowUnansweredMessage) {
				unanswered = unanswered || line[c.key] == boom
			}
			if !unanswered {
				t.Errorf("the log holds %v; want a %q line naming %s %s", linesOf(capture, rowUnansweredMessage), rowUnansweredMessage, c.key, boom)
			}
		})
	}

	// privatePod is a pod of a service whose account an operator's entry maps to PRIV for insider
	// (BROKER_EXCHANGE_ACCOUNTS), as TestAPrivateProjectsPodRequestIsDecidedListedAndShownOnlyToItsPeople
	// makes it: its requests and grants are PRIV's.
	privatePod := func(t *testing.T, m *Machine) (string, *ecdsa.PrivateKey) {
		t.Helper()
		set, err := kubernetesPolicy([]kubernetes.AccountEntry{{Account: fixtureSubject, Project: privProject, Person: insider}})
		if err != nil {
			t.Fatalf("exchange.NewSet: %v", err)
		}
		m.Exchange = set
		return newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-priv-panic")
	}

	t.Run("a row's own read on the pending list", func(t *testing.T) {
		m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
		pod, key := privatePod(t, m)
		plain, err := m.Create(t.Context(), pod, signRequest(t, m, key, "rotate the vendor key", "SHARED_KEY"), "")
		if err != nil || plain.RecordID == nil {
			t.Fatalf("PRIV's pod: Create(SHARED_KEY) = %+v, %v; want pending", plain, err)
		}
		tagged, err := m.Create(t.Context(), pod, signRequest(t, m, key, "deploy", "PRIV_HUMAN"), "")
		if err != nil || tagged.RecordID == nil {
			t.Fatalf("PRIV's pod: Create(PRIV_HUMAN) = %+v, %v; want pending", tagged, err)
		}
		if listed := pendingRecords(t, m, insider); !slices.Contains(listed, *tagged.RecordID) || !slices.Contains(listed, *plain.RecordID) {
			t.Fatalf("PendingForApprover(%s) before any panic = %v; want both of PRIV's pod's requests: the test is blind", insider, listed)
		}
		m.Projects = panicsAbout{inner: m.Projects, states: true}
		capture := captureRecords(m)

		listed := pendingRecords(t, m, insider)

		if !slices.Contains(listed, *plain.RecordID) {
			t.Errorf("the list leaves off the untagged request %s; want it listed: the list goes on", *plain.RecordID)
		}
		if slices.Contains(listed, *tagged.RecordID) {
			t.Errorf("the list holds the PRIV_HUMAN request %s, whose read panicked; want it left off, failing closed", *tagged.RecordID)
		}
		if !panicLogged(capture) {
			t.Errorf("the log holds %v; want an ERROR line of %q with its stack", linesOf(capture, readPanickedMessage), readPanickedMessage)
		}
	})

	t.Run("a row's own read on the grant list", func(t *testing.T) {
		m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
		pod, key := privatePod(t, m)
		retag(t, m,
			policytest.Secret("LIST_KEY", approversForm, policy.TierHuman, "list-v1"),
			taggedSecret("PRIV_LIST_KEY", approversForm, policy.TierHuman, privProject, "priv-list-v1"))
		withGroupApprovers(t, m, fixtureOperator)
		_, plain := approvedGrant(t, m, testAudience, pod, key, fixtureOperator, "LIST_KEY")
		_, tagged := approvedGrant(t, m, testAudience, pod, key, fixtureOperator, "PRIV_LIST_KEY")
		if listed := approverGrants(t, m, fixtureOperator); !slices.Equal(listed, []string{tagged, plain}) {
			t.Fatalf("GrantsForApprover(%s) before any panic = %v; want both of PRIV's group grants: %s and %s", fixtureOperator, listed, tagged, plain)
		}
		m.Projects = panicsAbout{inner: m.Projects, states: true}
		capture := captureRecords(m)

		listed := approverGrants(t, m, fixtureOperator)

		if !slices.Equal(listed, []string{plain}) {
			t.Errorf("the list = %v; want only untagged group grant %s, not PRIV_LIST_KEY grant %s whose read panicked", listed, plain, tagged)
		}
		if !panicLogged(capture) {
			t.Errorf("the log holds %v; want an ERROR line of %q with its stack", linesOf(capture, readPanickedMessage), readPanickedMessage)
		}
	})

	t.Run("a decision's question", func(t *testing.T) {
		m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
		boom := pendingList.row(t, m, "panic-decision", boomProject+"-1: rotate the boom key")
		m.Projects = panicsAbout{inner: m.Projects, project: boomProject}
		capture := captureRecords(m)

		if err := m.HideUnseen(t.Context(), boom, outsider); !errors.Is(err, ErrProjectAccessUnavailable) {
			t.Errorf("HideUnseen(the request naming BOOM-1, %s) = %v; want ErrProjectAccessUnavailable, failing closed", outsider, err)
		}
		if !panicLogged(capture) {
			t.Errorf("the log holds %v; want an ERROR line of %q with its stack", linesOf(capture, readPanickedMessage), readPanickedMessage)
		}
	})
}
