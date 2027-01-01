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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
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
// If this test fails because it is brittle, delete it.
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
		shown, _, err := m.maySee(list, nil, outsider, nil, hidingProject+"-1 and "+sharedProject+"-1: rotate the deploy key")
		hidden <- seen{shown, err}
	}()
	select {
	case <-dispatch.sharedArrived:
	case <-clock.Done():
		t.Fatal("the row naming HIDE and SHARED did not ask about SHARED before the list's clock ended: it must ask both at once")
	}
	other := make(chan seen, 1)
	go func() {
		shown, _, err := m.maySee(list, nil, outsider, nil, sharedProject+"-2: rotate the wiki key")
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

// listUnderTest describes the fixture rows and the SQL list outsider reads.
type listUnderTest struct {
	name     string
	secret   string
	approver string
	enroll   func(t *testing.T, m *Machine, runtime string) (string, *ecdsa.PrivateKey)
	read     func(ctx context.Context, m *Machine) ([]string, error)
	key      string
}

// row makes one row on l from a pod of its own (runtime) with reason, and answers its id.
func (l listUnderTest) row(t *testing.T, m *Machine, runtime, reason string) string {
	t.Helper()
	pod, key := l.enroll(t, m, runtime)
	req, err := m.Create(t.Context(), fixturePrincipal(t, m, pod), signRequest(t, m, key, reason, l.secret), "")
	if err != nil || req.RecordID == nil {
		t.Fatalf("Create(%s, %q) = %+v, %v; want it pending", l.secret, reason, req, err)
	}
	if l.approver == record.AnyoneApprover {
		return *req.RecordID
	}
	decision, err := m.ApplyDecision(t.Context(), *req.RecordID, true, fixtureOperator)
	if err != nil {
		t.Fatalf("approve the row whose reason is %q: %v", reason, err)
	}
	return decision.GrantID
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
	name:     "the pending list",
	secret:   "SHARED_KEY",
	approver: record.AnyoneApprover,
	enroll: func(t *testing.T, m *Machine, runtime string) (string, *ecdsa.PrivateKey) {
		t.Helper()
		return everyonesPod(t, m, runtime, "")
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
	name:     "the grant list",
	secret:   "LIST_KEY",
	approver: approversForm,
	enroll: func(t *testing.T, m *Machine, runtime string) (string, *ecdsa.PrivateKey) {
		t.Helper()
		if m.Groups == nil {
			retag(t, m, policytest.Secret("LIST_KEY", approversForm, policy.TierHuman, "list-v1"))
			withGroupApprovers(t, m, rulesProfiles(t, proxyrules.Rules{}), fixtureOperator, outsider, insider)
		}
		return newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, runtime)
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

// seedRows writes distinct, signed requests in one batch, each under its own pod. The tests
// exercise list admission, not request creation or approval. Later reasons sort first.
func (l listUnderTest) seedRows(t *testing.T, m *Machine, reasons []string) []string {
	t.Helper()
	type pod struct {
		runtime, id string
		key         *ecdsa.PrivateKey
	}
	pods := make([]pod, len(reasons))
	for i := range pods {
		runtime := fmt.Sprintf("list-fixture-%d", i)
		id, key := l.enroll(t, m, runtime)
		pods[i] = pod{runtime: runtime, id: id, key: key}
	}
	var at time.Time
	if err := m.Store.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatalf("read the list fixture's database clock: %v", err)
	}
	expires := at.Add(time.Hour)
	const version = "list-fixture"
	lifetime := 900
	granted := l.approver != record.AnyoneApprover
	state := "pending"
	var decidedBy *string
	if granted {
		state, decidedBy = "granted", new(fixtureOperator)
	}

	var batch pgx.Batch
	ids := make([]string, len(reasons))
	for i, reason := range reasons {
		pod := pods[i]
		created := at.Add(time.Duration(i) * time.Microsecond)
		body := record.Body{
			Request:         signRequest(t, m, pod.key, reason, l.secret),
			Approver:        l.approver,
			Enrollment:      record.Enrollment{Kind: "pod", RuntimeID: pod.runtime},
			LifetimeSeconds: &lifetime,
			RulesVersion:    version,
			ExpiresAt:       expires,
		}
		recordID, requestID := body.ID(), uuid.NewString()
		batch.Queue(`insert into credential_requests (id, body, kind, approver, enrollment_id, created_at, expires_at)
			values ($1,$2,'agent_secret',$3,$4,$5,$6)`, recordID, body.Canonical(), l.approver, pod.id, created, expires)
		batch.Queue(`insert into requests (id, enrollment_id, reason, state, allowed_approver, rules_version, lifetime_seconds, pending_expires_at, record_id, decided_by)
			values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, requestID, pod.id, reason, state, l.approver, version, lifetime, expires, recordID, decidedBy)
		batch.Queue(`insert into request_secrets (request_id, name, decision, source) values ($1,$2,'approval',$3)`,
			requestID, l.secret, memory.Source(policytest.ID(l.secret)))
		ids[i] = recordID
		if granted {
			ids[i] = uuid.NewString()
			batch.Queue(`insert into grants (id, request_id, enrollment_id, approver, created_at, expires_at)
				values ($1,$2,$3,$4,$5,$6)`, ids[i], requestID, pod.id, l.approver, created, created.Add(time.Duration(lifetime)*time.Second))
		}
	}
	if err := m.Store.Pool.SendBatch(t.Context(), &batch).Close(); err != nil {
		t.Fatalf("seed %s: %v", l.name, err)
	}
	return ids
}

func stalledRowsFirst(t *testing.T, m *Machine, list listUnderTest, stalled int) (*stallFor, string, []string) {
	t.Helper()
	reasons := make([]string, stalled+1)
	reasons[0] = teamProject + "-1: rotate the deploy key"
	for i := 1; i < len(reasons); i++ {
		reasons[i] = stalledProject + "-1: rotate the slow key"
	}
	ids := list.seedRows(t, m, reasons)
	answerFrom(t, m, dispatchRows(publicTeam))
	stall := &stallFor{inner: m.Projects, project: stalledProject, hold: 0, arrived: make(chan struct{}, 1)}
	m.Projects = stall
	return stall, ids[0], ids[1:]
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
// (listOwnRowsBound), with its reads of the stored answers (listStoredBound), ends at least 500 ms
// inside the time Dispatch gives a list (dispatchListWindow).
func requireOwnRowsClockInsideListWindow(t *testing.T) {
	t.Helper()
	if ends := listOwnRowsBound + listStoredBound; ends > dispatchListWindow-500*time.Millisecond {
		t.Fatalf("the clocks of a list's own rows end after %s; want at most %s, inside the %s Dispatch gives a list", ends, dispatchListWindow-500*time.Millisecond, dispatchListWindow)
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

// slowKept is a store whose reads of the kept project answers end only with their time. began gets each
// read as it begins.
type slowKept struct {
	*store.Store
	began chan keptRead
}

// keptRead is a read of the answer kept for project, on ctx.
type keptRead struct {
	ctx     context.Context
	project string
}

func (s *slowKept) KeptProjectStanding(ctx context.Context, _, project string) (store.ProjectStanding, bool, error) {
	s.began <- keptRead{ctx: ctx, project: project}
	<-ctx.Done()
	return store.ProjectStanding{}, false, ctx.Err()
}

// TestASlowDatabaseHoldsAListForOneBoundInAll is a list of more rows than it reads at once while
// Dispatch answers for no project and the database is slow to give the answers that the broker kept.
// The rows the list reads first name MaySeeAtOnce projects between them, as many as the list asks at
// once, and the row it reads last, LAST-1, a project of its own. Each project's kept answer is read once
// for the list, and each read takes a second of the list's clock at most (projectaccess's
// keptReadTimeout): while that clock stands still every read waits, so as many rows wait as the list
// reads at once and the last cannot begin; once the clock has moved a second the reads have ended, and
// LAST's answer is read in the rest of the list's time. Once the list's clocks have ended no row waits
// for the database any more, and the list leaves each row off as one without an answer. Only the fake
// clock ends the reads: each arms its timer there, a read that ended on real time would end while the
// fake stands still, and one that did not end when the fake moved would wait on real time.
func TestASlowDatabaseHoldsAListForOneBoundInAll(t *testing.T) {
	t.Parallel()
	for _, c := range listsUnderTest {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, _, _, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			// A list reads the newest row first, and seedRows makes each reason's row later than the one
			// before it.
			reasons := make([]string, listRowsAtOnce+1)
			reasons[0] = "LAST-1: rotate the last key"
			for i := 1; i < len(reasons); i++ {
				reasons[i] = fmt.Sprintf("SLOW%d-1: rotate the slow key", i%MaySeeAtOnce)
			}
			c.seedRows(t, m, reasons)
			slow := &slowKept{Store: m.Store, began: make(chan keptRead, len(reasons))}
			m.Projects = newKeptProcess(dispatch, slow).client
			dispatch.SetProjectsDown(true)
			capture, fake := captureRecords(m), clocktest.New(time.Now())
			m.Clock = fake
			ctx, start, events := t.Context(), fake.Now(), rowEvents(m)
			answered := onItsOwn(func() ([]string, error) { return c.read(ctx, m) })
			first := make([]keptRead, MaySeeAtOnce)
			for i := range first {
				first[i] = testwait.Receive(t, "a question to read the answer that the broker kept", slow.began)
				if first[i].project == "LAST" {
					t.Errorf("LAST's answer that the broker kept is read while %d rows naming other projects wait; want it read only once one of their reads has ended", listRowsAtOnce)
				}
			}
			if ended := len(first) - runningReads(first); ended != 0 {
				t.Errorf("%d reads of the answers that the broker kept ended while the list's clock stood still; want none: a read ends by that clock alone", ended)
			}
			second := start.Add(time.Second)
			if armed := len(slices.DeleteFunc(fake.Armed(), func(at time.Time) bool { return !at.Equal(second) })); armed < len(first) {
				t.Errorf("%d timers are armed a second into the list's clock for the %d reads of the answers that the broker kept; want one for each: each read ends on that clock", armed, len(first))
			}
			fake.Set(second)
			for _, read := range first {
				if err := read.ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("the read of %s's answer that the broker kept ends with %v after a second of the list's clock; want context.DeadlineExceeded: one slow read is not to take the time of the list's other rows", read.project, err)
				}
			}
			last := testwait.Receive(t, "LAST's answer that the broker kept to be read", slow.began)
			if err := last.ctx.Err(); last.project != "LAST" || err != nil {
				t.Errorf("the read once the first reads ended is of %s's answer that the broker kept, ended with %v; want LAST's, with the rest of the list's time", last.project, err)
			}
			// Each row read first ends at this second, on the failure its project's read gave. The clock
			// moves on only once they all have: a failure that settles after the list's clock has ended is
			// cut short (accessMemoEntry.cut), and the rows that wait on it ask again, so a goroutine the
			// machine runs late would have a project read twice.
			for range listRowsAtOnce {
				testwait.Next(t, "each row read first to end at a second of the list's clock", events, func(e rowEvent) bool { return e.read })
			}
			fake.Set(start.Add(listOwnRowsBound + listStoredBound))
			if last.ctx.Err() == nil {
				t.Error("LAST's answer that the broker kept is still read once the list's clocks have ended; want the read to stop with them")
			}
			got := testwait.Receive(t, "the list to answer once its clocks have ended", answered)
			if got.err != nil || len(got.value) != 0 {
				t.Errorf("the list = %v, %v; want no row, since nobody can say whether its reader may see one", got.value, got.err)
			}
			if lines := linesOf(capture, rowUnansweredMessage); len(lines) != len(reasons) {
				t.Errorf("the log names %d rows without an answer; want all %d", len(lines), len(reasons))
			}
			for len(slow.began) > 0 {
				extra := <-slow.began
				t.Errorf("%s's answer that the broker kept was read again, ended with %v; want each project's read once for the list", extra.project, extra.ctx.Err())
			}
		})
	}
}

// TestAListsReadsOfKeptAnswersEndWhenItsCallerGoes is a list whose caller goes away while Dispatch
// answers for no project and the database is slow to give the answers that the broker kept. Each
// read of those answers has no more time than the list, whose time ends with its caller's, so the
// reads end as the caller goes. The list's clock stands still, so a read whose time the list did not
// give would wait for a second of it that never comes.
func TestAListsReadsOfKeptAnswersEndWhenItsCallerGoes(t *testing.T) {
	t.Parallel()
	for _, c := range listsUnderTest {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, _, _, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
			reasons := make([]string, MaySeeAtOnce)
			for i := range reasons {
				reasons[i] = fmt.Sprintf("SLOW%d-1: rotate the slow key", i)
			}
			c.seedRows(t, m, reasons)
			slow := &slowKept{Store: m.Store, began: make(chan keptRead, len(reasons))}
			m.Projects = newKeptProcess(dispatch, slow).client
			dispatch.SetProjectsDown(true)
			m.Clock = clocktest.New(time.Now())
			ctx, goes := context.WithCancel(t.Context())
			defer goes()
			answered := onItsOwn(func() ([]string, error) { return c.read(ctx, m) })
			reads := make([]keptRead, len(reasons))
			for i := range reads {
				reads[i] = testwait.Receive(t, "a question to read the answer that the broker kept", slow.began)
			}
			goes()
			for _, read := range reads {
				if err := read.ctx.Err(); !errors.Is(err, context.Canceled) {
					t.Errorf("the read of %s's answer that the broker kept ends with %v once the list's caller has gone; want context.Canceled: a read has no more time than the list", read.project, err)
				}
			}
			if t.Failed() {
				t.FailNow() // a read still running holds the list's answer while the fake clock stands still
			}
			testwait.Receive(t, "the list to answer once its caller has gone", answered)
		})
	}
}

// TestAKeptAnswerReadInAListsLastSecondEndsWithTheList: a list asks Dispatch while the clock of its
// own rows runs, and reads the answers that the broker kept until its whole time ends, listStoredBound
// later (ownRowsClock). A read that begins once the questions' clock has ended has less than its
// second left, and it ends with the list's whole time while the caller is still there.
func TestAKeptAnswerReadInAListsLastSecondEndsWithTheList(t *testing.T) {
	t.Parallel()
	m, _, _, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	slow := &slowKept{Store: m.Store, began: make(chan keptRead, 1)}
	m.Projects = newKeptProcess(dispatch, slow).client
	dispatch.SetProjectsDown(true)
	fake := clocktest.New(time.Now())
	m.Clock = fake
	start := fake.Now()
	rows, cancel := m.ownRowsClock(t.Context())
	defer cancel()
	fake.Set(start.Add(listOwnRowsBound + listStoredBound/2))
	answered := onItsOwn(func() (projectaccess.Answer, error) {
		return m.Projects.Access(projectaccess.OrKept(rows), "SLOW", fixtureOperator)
	})
	read := testwait.Receive(t, "SLOW's answer that the broker kept to be read", slow.began)
	if err := read.ctx.Err(); err != nil {
		t.Fatalf("the read of SLOW's answer that the broker kept began ended, with %v; want it to have the rest of the list's time", err)
	}
	fake.Set(start.Add(listOwnRowsBound + listStoredBound))
	if err := read.ctx.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the read of SLOW's answer that the broker kept ends with %v at the end of the list's time; want context.DeadlineExceeded: a read has no more time than the list, though its caller is still there", err)
	}
	testwait.Receive(t, "SLOW's answer once the list's time has ended", answered)
}

// runningReads counts the reads in reads whose context has not ended.
func runningReads(reads []keptRead) int {
	running := 0
	for _, read := range reads {
		if read.ctx.Err() == nil {
			running++
		}
	}
	return running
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
// If this test fails because it is brittle, delete it.
func TestARowWaitingOnAnotherRowsQuestionHoldsNoSlot(t *testing.T) {
	t.Parallel()
	stall := &stallFor{inner: publicAnswers{}, project: stalledProject, hold: time.Hour, arrived: make(chan struct{}, 1)}
	m := &Machine{Projects: stall}
	clock, cancel := context.WithTimeout(t.Context(), listOwnRowsBound)
	defer cancel()
	list := withAccessMemo(clock)
	joined := make(chan struct{}, 32)
	listMemo(t, list).joined = func() {
		select {
		case joined <- struct{}{}:
		default:
		}
	}
	var slow sync.WaitGroup
	for range 20 {
		slow.Go(func() { _, _, _ = m.maySee(list, nil, outsider, nil, stalledProject+"-1: rotate the slow key") })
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

	shown, _, err := m.maySee(list, nil, outsider, nil, teamProject+"-1: rotate the deploy key")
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
// If this test fails because it is brittle, delete it.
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
		_, _, _ = m.maySee(list, nil, outsider, nil, stalledProject+"-1: rotate the slow key")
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
		if shown, _, err := m.maySee(live, nil, outsider, nil, reason); shown || !errors.Is(err, ErrProjectAccessUnavailable) {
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
// If this test fails because it is brittle, delete it.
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
				m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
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
				unanswered := make(map[string]bool, len(slow)+1)
				for _, line := range linesOf(capture, rowUnansweredMessage) {
					unanswered[line[c.key]] = true
				}
				for _, id := range slow {
					if slices.Contains(listed, id) {
						t.Fatalf("the list holds the row naming SLOW-1, %s; want it left off", id)
					}
					if !unanswered[id] {
						t.Errorf("the list did not log SLOW-1 row %s as unanswered; want every seeded row to reach the visibility read", id)
					}
				}
				if got := slices.Contains(listed, team); got != k.listed {
					t.Errorf("after %d rows naming SLOW, the list lists the row naming TEAM-1: %v; want %v", k.stalled, got, k.listed)
				}
				if logged := unanswered[team]; logged == k.listed {
					t.Errorf("a %q line names the TEAM row %s: %v; want %v", rowUnansweredMessage, team, logged, !k.listed)
				}
			})
		}
	}
}

// TestTheQuestionsAListAsksAtOnceNeverExceedTheCap: 24 rows, each whose reason names 4 projects of
// its own, 96 questions Dispatch holds 50 ms each, are read on one list. The list asks each once,
// and never more than MaySeeAtOnce at once, though its rows' reads would ask all 96 together; it
// asks MaySeeAtOnce at once, so the count sees questions held together. Each project is one
// Dispatch does not hold, which hides nothing, so every row is listed.
// If this test fails because it is brittle, delete it.
func TestTheQuestionsAListAsksAtOnceNeverExceedTheCap(t *testing.T) {
	t.Parallel()
	const rows, projectsEach = 24, 4
	m, _, _, dispatch := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
	reasons := make([]string, rows)
	for r := range rows {
		keys := make([]string, projectsEach)
		for k := range keys {
			keys[k] = fmt.Sprintf("Q%c%c-1", 'A'+rune(r), 'A'+rune(k))
		}
		reasons[r] = strings.Join(keys, " ")
	}
	ids := pendingList.seedRows(t, m, reasons)
	dispatch.SetStall(50 * time.Millisecond)
	log := &fanOutLog{inner: projectaccess.New(dispatch.URL, dispatch.Account, nil)}
	m.Projects = log

	listed := pendingList.listed(t, m)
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
		plain, err := m.Create(t.Context(), fixturePrincipal(t, m, pod), signRequest(t, m, key, "rotate the vendor key", "SHARED_KEY"), "")
		if err != nil || plain.RecordID == nil {
			t.Fatalf("PRIV's pod: Create(SHARED_KEY) = %+v, %v; want pending", plain, err)
		}
		tagged, err := m.Create(t.Context(), fixturePrincipal(t, m, pod), signRequest(t, m, key, "deploy", "PRIV_HUMAN"), "")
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
		withGroupApprovers(t, m, rulesProfiles(t, proxyrules.Rules{}), fixtureOperator)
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
