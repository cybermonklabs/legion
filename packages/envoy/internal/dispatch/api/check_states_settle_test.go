package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestTwoWritersAndTheSettlerEndWithThePublishedStateDispatchComputes(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	a, b := rig.settler, rig.newSettler(t, "check states of a second process")
	settleOwedBy(t, rig.database, b)
	ctx := poolguard.WithTransactionTracking(t.Context())
	var k1 []checkStatesEvent

	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); held {
		t.Fatalf("step 1: a state of k1 at H1 is published before #70 is at H1: %s/%s", row.state, row.reason)
	}
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "step 1", eventsOfCheck(settleBy(t, rig, b), "k1", eachHeadH1), stateWant{"k1", eachHeadH1, "no", "no_result"})
	wantPublishedIsComputed(t, "step 1", rig, "k1", eachHeadH1)

	pass := eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	hold := newHoldOnce(t)
	a.hooks.afterCompute = hold.hook
	after := lastEventID(t, rig.database)
	settled := make(chan [3]bool, 1)
	go func() {
		ran, failed, owed := a.settle(ctx, rig.issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	hold.await(t, "A's settle")
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Fatalf("step 2: A published %v while it was held after its compute, want nothing before its release", eventLines(events))
	}
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); !held || row.state != "no" || row.reason != "no_result" {
		t.Fatalf("step 2: while A is held after its compute, the stored state of k1 at H1 is %s/%s (held %v), want no/no_result, step 1's", row.state, row.reason, held)
	}
	if retracted := retractAsPerson(t, rig.handler, pass, "Writer 2 retracts the pass."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	if ran, _, _ := b.settle(ctx, rig.issue); ran {
		t.Fatal("B settled ACME-1 while A held its lease")
	}
	hold.release()
	if outcome := <-settled; outcome != [3]bool{true, false, false} {
		t.Fatalf("A's settle answered ran, failed, owed = %v, want a settle that ran and left nothing", outcome)
	}
	a.hooks.afterCompute = nil
	step := eventsOfCheck(checkStateEventsAfter(t, rig.database, after), "k1", eachHeadH1)
	wantEvents(t, "step 2", step, stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "no_result"})
	k1 = append(k1, step...)
	wantPublishedIsComputed(t, "step 2", rig, "k1", eachHeadH1)

	pass = eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	step = eventsOfCheck(settleBy(t, rig, a), "k1", eachHeadH1)
	wantEvents(t, "step 3, A", step, stateWant{"k1", eachHeadH1, "yes", ""})
	k1 = append(k1, step...)
	if retracted := retractAsPerson(t, rig.handler, pass, "Writer 2 retracts the pass again."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's second retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	step = eventsOfCheck(settleBy(t, rig, b), "k1", eachHeadH1)
	wantEvents(t, "step 3, B", step, stateWant{"k1", eachHeadH1, "no", "no_result"})
	k1 = append(k1, step...)
	wantPublishedIsComputed(t, "step 3", rig, "k1", eachHeadH1)

	pass = eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	if retracted := retractAsPerson(t, rig.handler, pass, "Writer 2 retracts before a settle."); retracted.Code != http.StatusCreated {
		t.Fatalf("writer 2's third retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
	}
	if events := settleBy(t, rig, a); len(events) != 0 {
		t.Fatalf("step 4: a record and its retraction settled together published %v, want nothing", eventLines(events))
	}
	wantPublishedIsComputed(t, "step 4", rig, "k1", eachHeadH1)

	writer3, err := rig.database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin writer 3: %v", err)
	}
	testcleanup.Add(t, func() { _ = writer3.Rollback(context.Background()) })
	writerFail(t, rig, func(ctx context.Context, sql string, args ...any) error {
		_, err := writer3.Exec(ctx, sql, args...)
		return err
	}, "k1", eachHeadH1)
	var writer3Marks []int64
	if err := writer3.QueryRow(context.Background(),
		`select coalesce(array_agg(id order by id), '{}') from check_states_owed where issue_key = $1`, rig.issue).Scan(&writer3Marks); err != nil {
		t.Fatalf("read writer 3's marks: %v", err)
	}
	eachHeadResult(t, rig.handler, rig.issue, "k2", "implementer", "pass", eachHeadH1)
	k2Marks := markIDs(marksHeld(t, rig.database, rig.issue))
	if len(writer3Marks) == 0 || len(k2Marks) == 0 || writer3Marks[len(writer3Marks)-1] >= k2Marks[0] {
		t.Fatalf("step 5: writer 3's marks are %v and the marks of k2's pass %v, want marks of each, writer 3's of the lower ids", writer3Marks, k2Marks)
	}
	hold = newHoldOnce(t)
	a.hooks.afterCompute = hold.hook
	after = lastEventID(t, rig.database)
	go func() {
		ran, failed, owed := a.settle(ctx, rig.issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	hold.await(t, "A's settle of k2")
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Fatalf("step 5: A published %v while it was held after its compute, want nothing before its release", eventLines(events))
	}
	if err := writer3.Commit(context.Background()); err != nil {
		t.Fatalf("commit writer 3: %v", err)
	}
	hold.release()
	if outcome := <-settled; outcome != [3]bool{true, false, false} {
		t.Fatalf("A's settle in step 5 answered ran, failed, owed = %v, want a settle that ran and left nothing", outcome)
	}
	a.hooks.afterCompute = nil
	events := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "step 5", events, stateWant{"k2", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "fail"})
	k1 = append(k1, eventsOfCheck(events, "k1", eachHeadH1)...)
	wantPublishedIsComputed(t, "step 5", rig, "k1", eachHeadH1)

	wantEvents(t, "the events of k1 at H1 after step 1", k1,
		stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "no_result"},
		stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k1", eachHeadH1, "no", "no_result"},
		stateWant{"k1", eachHeadH1, "no", "fail"})
}

type loopReport struct {
	at, made time.Time
	armed    bool
}

type loopWaits struct {
	reports testwait.Stream[loopReport]
	count   atomic.Int64
}

func anyLoopReport(loopReport) bool { return true }

func runServedCheckStatesLoop(t *testing.T, rig *checkStatesRig, wake <-chan struct{}) *loopWaits {
	t.Helper()
	if rig.served.checkStatesSchedule != checkStatesProduction {
		t.Fatalf("the server runs the schedule %+v, want production's %+v", rig.served.checkStatesSchedule, checkStatesProduction)
	}
	waits := &loopWaits{}
	rig.served.checkStatesHooks.waiting = func(at time.Time, armed bool) {
		waits.count.Add(1)
		waits.reports.Add(loopReport{at: at, made: time.Now(), armed: armed})
	}
	leases, err := rig.callers.For("check states loop")
	if err != nil {
		t.Fatalf("reserve the loop's lease connection: %v", err)
	}
	background := rig.served.background()
	runCheckStatesLoop(t, func(ctx context.Context, wake <-chan struct{}) { background.RunCheckStates(ctx, leases, wake) }, wake)
	return waits
}

type checkStatesHub struct {
	wake                    <-chan struct{}
	connected, disconnected chan struct{}
	gate                    chan struct{}
	pid                     atomic.Uint32
}

func startCheckStatesHub(t *testing.T, database *store.Store) *checkStatesHub {
	t.Helper()
	h := &checkStatesHub{connected: make(chan struct{}, 8), disconnected: make(chan struct{}, 8), gate: make(chan struct{})}
	dials := 0
	hub := &pglisten.Hub{Owner: "check states test", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		dials++
		if dials > 1 {
			select {
			case <-h.gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		conn, err := database.Pool.Listener(ctx)
		if err == nil {
			h.pid.Store(conn.PgConn().PID())
		}
		return conn, err
	}}
	h.wake = hub.Wake(CheckStatesOwedChannel)
	hub.OnConnected(func() { h.connected <- struct{}{} })
	hub.OnDisconnected(func() { h.disconnected <- struct{}{} })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); hub.Run(ctx) }()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the check states hub to stop", done)
	})
	testwait.Receive(t, "the hub's first LISTEN", h.connected)
	testwait.Until(t, "the hub's signal after its first LISTEN", func() (int, bool) { return len(h.wake), len(h.wake) == 1 })
	return h
}

func (h *checkStatesHub) disconnect(t *testing.T, database *store.Store) {
	t.Helper()
	pid := h.pid.Load()
	var ended bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select pg_terminate_backend($1)`, int32(pid)).Scan(&ended); err != nil || !ended {
		t.Fatalf("end the backend of the hub's connection, pid %d: ended %t, %v", pid, ended, err)
	}
	testwait.Receive(t, "the hub to close its connection", h.disconnected)
}

func (h *checkStatesHub) reconnect(t *testing.T) {
	t.Helper()
	close(h.gate)
	testwait.Receive(t, "the hub's LISTEN on its new connection", h.connected)
}

func startIdleHubbedLoop(t *testing.T, rig *checkStatesRig) (*checkStatesHub, *loopWaits) {
	t.Helper()
	hub := startCheckStatesHub(t, rig.database)
	loop := runServedCheckStatesLoop(t, rig, hub.wake)
	for _, what := range []string{"the loop's attempt at start", "the loop's attempt the first LISTEN's signal earned"} {
		if attempt := testwait.Next(t, what, &loop.reports, anyLoopReport); !attempt.armed {
			t.Fatalf("%s is a rest, want an armed attempt", what)
		}
	}
	if rest := testwait.Next(t, "the loop's wait once those passes ended", &loop.reports, anyLoopReport); rest.armed {
		t.Fatalf("with nothing owed and no mark held for later, the loop armed its timer for %s on, want no timer", rest.at.Sub(rest.made))
	}
	return hub, loop
}

func TestAMarkWrittenBeforeTheSettlerStartsIsSettledByItsPassAtStart(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	after := lastEventID(t, rig.database)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
	loop := runServedCheckStatesLoop(t, rig, make(chan struct{}))
	if start := testwait.Next(t, "the loop's attempt at start", &loop.reports, anyLoopReport); !start.armed {
		t.Fatalf("the loop's first report is a rest: it ran no pass at its start, so the mark written before it stays owed (%d marks of %s)",
			marksOf(t, rig.database, rig.issue), rig.issue)
	}
	if rest := testwait.Next(t, "the loop's wait after its pass at start", &loop.reports, anyLoopReport); rest.armed {
		t.Fatalf("after its pass at start the loop armed its timer for %s on, want no timer: nothing is owed and no mark is held for later", rest.at.Sub(rest.made))
	}
	wantEvents(t, "the pass at start", checkStateEventsAfter(t, rig.database, after), stateWant{"k1", eachHeadH1, "no", "fail"})
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("the pass at start left %d marks of %s", left, rig.issue)
	}
}

func TestWindowReadinessWakeSurvivesAnOlderSettlerDrainingItsMark(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(t.Context())
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	settleOwed(t, rig)
	want := report.TaskGitHubReadinessWake{Repository: ciJobRepository, Number: 70, Head: eachHeadH1}
	rig.exec(t, `
		insert into workflow_task_github_readiness_owed (issue_key, repository, number, head, basis, pending)
		values ($1, $2, $3, $4, '["main", "base", "APPROVED", "MERGEABLE", null]', true)`,
		rig.issue, want.Repository, want.Number, want.Head)
	rig.owe(t, rig.issue)
	rig.exec(t, `delete from check_states_owed where issue_key = $1`, rig.issue)

	after := lastEventID(t, rig.database)
	rig.settler.hooks.afterCompute = func(issue string) {
		var count int
		if err := rig.database.Pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and id > $2 and type = $3`,
			issue, after, report.TaskGitHubReadinessChangedEvent).Scan(&count); err != nil || count != 0 {
			t.Errorf("before the new settler committed: typed wakes = %d, error = %v", count, err)
		}
	}
	rig.settler.pass(ctx)

	var got report.TaskGitHubReadinessWake
	if err := rig.database.Pool.QueryRow(ctx, `select payload from events where issue_key = $1 and id > $2 and type = $3`,
		rig.issue, after, report.TaskGitHubReadinessChangedEvent).Scan(&got); err != nil || got != want {
		t.Fatalf("typed issue wake after settlement = %+v, error = %v, want %+v", got, err, want)
	}
	rig.settler.pass(ctx)
	var count int
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and id > $2 and type = $3`,
		rig.issue, after, report.TaskGitHubReadinessChangedEvent).Scan(&count); err != nil || count != 1 {
		t.Fatalf("typed issue wakes after a second pass = %d, error = %v, want one", count, err)
	}
}

func TestApprovingAVerificationChangeWakesCheckSettlementAtTheSameHead(t *testing.T) {
	t.Parallel()
	const check = "receipt"
	rig := newCheckStatesRig(t, checkStatesBlock(check, ciCheckOrdinary, "The command exits successfully."))
	publishGatedSteps(t, rig.handler, ciJobProject, []string{model.GatedStepSpec})
	approveVersion(t, rig.handler, rig.verification, "alice", 1)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	eachHeadResult(t, rig.handler, rig.issue, check, "tester", "pass", eachHeadH1)
	wantEvents(t, "the approved v1 pass", settleOwed(t, rig), stateWant{check, eachHeadH1, "yes", ""})

	rig.upload(t, rig.issue, checkStatesBlock(check, ciCheckOrdinary, "The command exits successfully and prints a receipt."))
	if draft := settleOwed(t, rig); len(draft) != 0 {
		t.Errorf("the unapproved draft published %v, want no change to the standing pass", eventLines(draft))
	}
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("the draft settle left %d marks; approval must be the only new cause of settlement", left)
	}
	hub := startCheckStatesHub(t, rig.database)
	testwait.Receive(t, "the first LISTEN's wake", hub.wake)

	approveVersion(t, rig.handler, rig.verification, "alice", 2)
	if due := dueMarksHeld(t, rig.database, rig.issue); due == 0 {
		t.Fatal("approving Verification v2 left no due check-state mark")
	}
	testwait.Receive(t, "the wake from approving Verification v2", hub.wake)
	events := settleOwed(t, rig)
	wantEvents(t, "approval at the unchanged head", events, stateWant{check, eachHeadH1, "no", "no_result"})
	event := events[0]
	if version := event.Payload.CheckVersion; version == nil || *version != 2 ||
		!slices.Equal(event.Payload.PullRequests, []int{70}) || len(event.Payload.Results) != 0 {
		t.Fatalf("approval published %+v, want version 2 of the check for the same pull request, with no result that counts", event.Payload)
	}
	wantQuiet(t, "approval made the pass stale", events, false)
}

func TestRequestingChangesToApprovedVerificationRestoresThePriorApproval(t *testing.T) {
	t.Parallel()
	const check = "receipt"
	rig := newCheckStatesRig(t, checkStatesBlock(check, ciCheckOrdinary, "The command exits successfully."))
	publishGatedSteps(t, rig.handler, ciJobProject, []string{model.GatedStepSpec})
	approveVersion(t, rig.handler, rig.verification, "alice", 1)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	eachHeadResult(t, rig.handler, rig.issue, check, "tester", "pass", eachHeadH1)
	wantEvents(t, "the approved v1 pass", settleOwed(t, rig), stateWant{check, eachHeadH1, "yes", ""})

	rig.upload(t, rig.issue, checkStatesBlock(check, ciCheckOrdinary, "The command exits successfully and prints a receipt."))
	approveVersion(t, rig.handler, rig.verification, "alice", 2)
	wantEvents(t, "the approved v2 check", settleOwed(t, rig), stateWant{check, eachHeadH1, "no", "no_result"})
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("settling the approval of v2 left %d marks; requesting changes must supply the next mark", left)
	}

	review := reviewDocument(t, rig.handler, rig.verification, "alice", "changes_requested", "Keep the receipt optional.")
	if review.Version != 2 || review.State != "changes_requested" {
		t.Fatalf("review = %+v, want changes requested on v2", review)
	}
	t.Run("settle", func(t *testing.T) {
		if due := dueMarksHeld(t, rig.database, rig.issue); due == 0 {
			t.Fatal("requesting changes to approved Verification v2 left no due check-state mark")
		}
		wantEvents(t, "the pass of v1 restored at the same head", settleOwed(t, rig), stateWant{check, eachHeadH1, "yes", ""})
	})
	t.Run("read", func(t *testing.T) {
		got := checkOf(t, readResults(t, rig.handler, rig.issue), check)
		if got.Version != 1 || got.PassStands.Answer != model.PassStandsYes {
			t.Errorf("current check version = %d, pass = %s; want v1 with its pass restored", got.Version, got.PassStands.Answer)
		}
	})
	t.Run("record", func(t *testing.T) {
		response := recordResult(t, rig.handler, rig.issue, resultBody(check, "pass", eachHeadH1, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record a pass after requesting changes to v2: status=%d body=%s", response.Code, response.Body.String())
		}
		if got := decodeBody[recordedResult](t, response).Result.CheckVersion; got != 1 {
			t.Errorf("recorded check version = %d, want 1", got)
		}
	})
}

func TestChangingAProjectsApprovalRequirementOwesCheckSettlement(t *testing.T) {
	t.Parallel()
	const check = "receipt"
	rig := newCheckStatesRig(t, checkStatesBlock(check, ciCheckOrdinary, "The command exits successfully."))
	publishGatedSteps(t, rig.handler, ciJobProject, []string{model.GatedStepSpec})
	approveVersion(t, rig.handler, rig.verification, "alice", 1)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	eachHeadResult(t, rig.handler, rig.issue, check, "tester", "pass", eachHeadH1)
	wantEvents(t, "the original pass", settleOwed(t, rig), stateWant{check, eachHeadH1, "yes", ""})

	rig.upload(t, rig.issue, checkStatesBlock(check, ciCheckOrdinary, "The command exits successfully and prints a receipt."))
	if draft := settleOwed(t, rig); len(draft) != 0 {
		t.Fatalf("the draft published %v instead of keeping the approved result", eventLines(draft))
	}
	publishGatedSteps(t, rig.handler, ciJobProject, []string{model.GatedStepCriteria})
	if marks := marksOf(t, rig.database, rig.issue); marks != 0 {
		t.Fatalf("changing the named step without changing the approval requirement left %d marks", marks)
	}

	publishGatedSteps(t, rig.handler, ciJobProject, []string{})
	wantEvents(t, "stopping approval at the same head", settleOwed(t, rig), stateWant{check, eachHeadH1, "no", "no_result"})

	publishGatedSteps(t, rig.handler, ciJobProject, []string{model.GatedStepSpec})
	wantEvents(t, "requiring approval again at the same head", settleOwed(t, rig), stateWant{check, eachHeadH1, "yes", ""})
}

func TestAMarkWrittenWhileTheHubHasNoConnectionIsSettledByThePassAfterItsNextLISTEN(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	hub, loop := startIdleHubbedLoop(t, rig)

	hub.disconnect(t, rig.database)
	reported := loop.count.Load()
	after := lastEventID(t, rig.database)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
	if due := dueMarksHeld(t, rig.database, rig.issue); due == 0 {
		t.Fatalf("the tester's fail left no due mark of %s", rig.issue)
	}
	if more := loop.count.Load() - reported; more != 0 {
		t.Fatalf("the loop reported %d waits while the hub had no connection, want none: no wake and no timer may start a pass", more)
	}

	hub.reconnect(t)
	testwait.Next(t, "the loop to rest after the pass the hub's new LISTEN earned", &loop.reports, func(report loopReport) bool { return !report.armed })
	wantEvents(t, "the pass after the new LISTEN", checkStateEventsAfter(t, rig.database, after), stateWant{"k1", eachHeadH1, "no", "fail"})
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("the pass after the new LISTEN left %d marks of %s", left, rig.issue)
	}
}

func TestJoinedSettlementRetriesAStaleReadWithBackoff(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	settleOwed(t, rig)
	rig.owe(t, rig.issue)
	ctx := poolguard.WithTransactionTracking(t.Context())

	for _, round := range []struct {
		failures int64
		later    bool
	}{{failures: 0}, {failures: 1, later: true}} {
		marks, failures, err := dueMarksOf(ctx, rig.database.Pool, rig.issue)
		if err != nil || len(marks) != 1 || failures != round.failures {
			t.Fatalf("stale retry round %d started with marks %v and %d failures: %v", round.failures, marks, failures, err)
		}
		if _, err := rig.settler.publish(ctx, rig.issue, marks, failures, checkStatesComputed{recheckJoined: true}); err != nil {
			t.Fatal(err)
		}
		left := marksHeld(t, rig.database, rig.issue)
		if len(left) != 1 || left[0].id == marks[0] || left[0].failures != failures+1 || (left[0].dueIn > 0) != round.later {
			t.Fatalf("stale retry round %d left %+v, want one new mark with %d failures and due later=%t", failures, left, failures+1, round.later)
		}
	}
}

type receiptCoverageQueryer struct {
	store.Queryer
	samples int
}

func (q *receiptCoverageQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "from ci_event_positions") {
		q.samples++
	}
	return q.Queryer.QueryRow(ctx, sql, args...)
}

func TestTheSettlerRetriesWhileAnotherRepositoryHasAPendingCIReceipt(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	ctx, pool := t.Context(), rig.database.Pool
	_, url := testnats.Start(t)
	client := bustest.Client(t, url, bustest.Answered(t, bus.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	receipts, err := client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := client.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil || !consumer.Exists {
		t.Fatalf("receipt consumer: %+v, %v", consumer, err)
	}
	rig.exec(t, `insert into ci_event_positions
		(durable, worker, stream_epoch, consumer_created, last_applied_seq, last_applied_published_at, last_commit_at)
		values ($1, 0, $2, $3, 0, now(), now())`, cievidence.ReceiptsDurable, receipts.Epoch, consumer.Created)
	coverage := &receiptCoverageQueryer{Queryer: pool}
	reader := cievents.NewServingReader(coverage, client)
	rig.settler.evidence = reader
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.ci.webhook(ciJobRepository, eachHeadH3, checkStatesJob, 902, "completed", "success", ciRunCompletedAt)
	rig.exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 70, $2, now())`,
		ciJobRepository, eachHeadH3)
	before := settleOwed(t, rig)
	wantCISuccess(t, "repository A's current head before a receipt is pending", eventsOfCheck(before, "k3", eachHeadH1), eachHeadH1)
	wantCISuccess(t, "repository A's former head before a receipt is pending", eventsOfCheck(before, "k3", eachHeadH3), eachHeadH3)
	if coverage.samples != 1 {
		t.Errorf("settling repository A sampled receipt coverage %d times for its two heads, want 1", coverage.samples)
	}

	body := map[string]any{
		"repository": map[string]any{"full_name": "acme/other"},
		"sha":        eachHeadH2, "context": "build", "state": "success",
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	input := contracts.GithubEnvelopeInput{
		Event: "status", Delivery: "other-repository-settler-receipt", Body: body, EventID: "other-repository-settler-event",
	}
	ciCopy, ok := contracts.GithubCICopy(input, raw)
	if !ok {
		t.Fatal("the status of repository B produced no CI copy")
	}
	ciCopy.Topic = contracts.GitHubCICopyReferenceStreamSubject(ciCopy.Topic)
	publish := func(item contracts.Envelope, stream string) uint64 {
		t.Helper()
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		ack, err := js.Publish(item.Topic, data)
		if err != nil || ack.Stream != stream || ack.Sequence == 0 {
			t.Fatalf("store %s for repository B: ack=%+v, err=%v", stream, ack, err)
		}
		return ack.Sequence
	}
	copies, err := client.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := contracts.GitHubCIReceiptForCopy(input, publish(ciCopy, cievidence.CopiesStream), copies.Epoch)
	if err != nil {
		t.Fatal(err)
	}
	receiptSeq := publish(contracts.GitHubCIReceiptForDispatch(ciCopy, receipt), cievidence.ReceiptsStream)
	head, err := reader.Read(ctx, ciJobRepository, eachHeadH1)
	if err != nil || !head.Known || len(head.Missing) != 1 || head.Missing[0].Reason != cievents.GapCIReceiptsUnprocessed {
		t.Fatalf("repository A with repository B's pending receipt: known=%t, gaps=%+v, err=%v", head.Known, head.Missing, err)
	}

	rig.owe(t, rig.issue)
	began := databaseNow(t, pool)
	if events := settleOwed(t, rig); len(events) != 0 {
		t.Errorf("settling repository A published events while repository B's receipt was pending: %+v", events)
	}
	var state string
	if err := pool.QueryRow(ctx, `select state from check_states
		where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'k3'`,
		rig.issue, ciJobRepository, eachHeadH1).Scan(&state); err != nil || state != "yes" {
		t.Errorf("repository A's published check is %q (%v), want its earlier pass", state, err)
	}
	retry := marksHeld(t, rig.database, rig.issue)
	wantRetryDuring(t, retry, began, databaseNow(t, pool), rig.settler.schedule.retry)

	sub, err := js.PullSubscribe(cievidence.ReceiptsSubjects, "", natsgo.Bind(cievidence.ReceiptsStream, cievidence.ReceiptsDurable))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	deliveries, err := sub.Fetch(1, natsgo.Context(ctx))
	if err != nil || len(deliveries) != 1 {
		t.Fatalf("fetch repository B's receipt: deliveries=%d, err=%v", len(deliveries), err)
	}
	delivery := deliveries[0]
	position, err := delivery.Metadata()
	if err != nil || position.Stream != cievidence.ReceiptsStream || position.Sequence.Stream != receiptSeq {
		t.Fatalf("repository B receipt position: %+v, err=%v", position, err)
	}
	cieventstest.Apply(t, pool, cievents.Raw{
		Subject: delivery.Subject, Data: delivery.Data, Stream: position.Stream,
		StreamEpoch: receipts.Epoch, StreamSeq: receiptSeq, PublishedAt: position.Timestamp,
	})
	rig.exec(t, `update ci_event_positions set last_applied_seq = $1 where durable = $2 and worker = 0`,
		int64(receiptSeq), cievidence.ReceiptsDurable)
	if err := delivery.AckSync(); err != nil {
		t.Fatal(err)
	}
	head, err = reader.Read(ctx, ciJobRepository, eachHeadH1)
	if err != nil || !head.Whole() {
		t.Fatalf("repository A after applying B's receipt: known=%t, gaps=%+v, err=%v", head.Known, head.Missing, err)
	}
	if marks := marksHeld(t, rig.database, rig.issue); !slices.Equal(markIDs(marks), markIDs(retry)) {
		t.Fatalf("applying B's receipt left A's marks %+v, want only the original retry %+v", marks, retry)
	}

	rig.exec(t, `update check_states_owed set due_at = now() where id = $1`, retry[0].id)
	coverage.samples = 0
	wantEvents(t, "repository A's retry after B's receipt was processed", settleOwed(t, rig))
	if coverage.samples != 1 {
		t.Errorf("retrying repository A sampled receipt coverage %d times for its two heads, want 1", coverage.samples)
	}
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Errorf("repository A's completed retry left %d marks, want none", left)
	}
}

// TestTheSettlersTimerIsSetToTheDueTimeOfTheEarliestMarkHeldForLater: the loop runs as the server
// runs it, woken by a hub of its own, and rests with no timer. (a) Once the server's reads of
// Dispatch's CI record fail, a write marks the issue. The settle leaves a retry mark without
// publishing k3, and the loop arms its timer for that mark.
// (b) A mark due 5 minutes on is inserted as another process's settle
// leaves one, the release before this one's included: its insert notifies
// (check_states_owed_notify_later), so the resting loop wakes and arms its timer for that due time.
// (c) With its timer armed for a mark due 10 minutes on, the loop is woken by a mark due 5
// minutes on and moves its timer earlier, to the new mark's due time: the earliest of the marks
// held, read while a later timer stands. Each fails at a loop that, idle, arms its timer a second
// on, a period; without the migration's trigger, and with no periodic pass, (b)'s and
// (c)'s loops never wake; with the latest due time read in place of the earliest, (c)'s loop
// keeps its timer for the later mark.
func TestTheSettlersTimerIsSetToTheDueTimeOfTheEarliestMarkHeldForLater(t *testing.T) {
	t.Parallel()
	deadline := func(t *testing.T, rig *checkStatesRig, loop *loopWaits, what string, due, processBefore, dbBefore time.Time) {
		t.Helper()
		armed := testwait.Next(t, what, &loop.reports, func(report loopReport) bool {
			return report.armed && report.at.Sub(report.made) > checkStatesProduction.minGap
		})
		dbAfter := databaseNow(t, rig.database.Pool)
		wait, most, least := armed.at.Sub(armed.made), due.Sub(dbBefore), due.Sub(dbAfter)-armed.made.Sub(processBefore)
		if wait > most+time.Millisecond || wait < least-time.Millisecond {
			t.Fatalf("%s: the loop armed its timer %s on, want the wait to the mark's due time %s: between %s and %s", what, wait, due, least, most)
		}
	}
	t.Run("a mark its own settle left", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		wantCISuccess(t, "k3 at H1", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), eachHeadH1)
		if held := marksOf(t, rig.database, rig.issue); held != 0 {
			t.Fatalf("the settle of #70 at H1 left %d marks of %s, want none", held, rig.issue)
		}
		rig.served.deps.CIEvidence = failingCIReader{err: errors.New("the CI record's tables do not answer")}
		_, loop := startIdleHubbedLoop(t, rig)
		after := lastEventID(t, rig.database)
		processBefore, dbBefore := time.Now(), databaseNow(t, rig.database.Pool)
		rig.exec(t, `with unpublished as (
			update check_states set event_seq = 0 where issue_key = $1 and check_block_id = 'k3'
			returning issue_key
		) select check_states_owe(issue_key) from unpublished`, rig.issue)
		testwait.Until(t, "the loop's settle to leave a CI retry mark", func() ([]checkStateMark, bool) {
			marks := marksHeld(t, rig.database, rig.issue)
			return marks, len(marks) == 1 && marks[0].failures == 1
		})
		marks := marksHeld(t, rig.database, rig.issue)
		if len(marks) != 1 || marks[0].failures != 1 || marks[0].dueIn <= 2*checkStatesProduction.minGap {
			t.Fatalf("the marks of %s after the settle are %+v, want one retry mark, due %s on", rig.issue, marks, checkStatesProduction.retry)
		}
		deadline(t, rig, loop, "the loop's timer after the settle that left its retry mark", marks[0].dueAt, processBefore, dbBefore)
		wantEvents(t, "the loop's failed CI read", checkStateEventsAfter(t, rig.database, after))
		var state string
		var seq int64
		err := rig.database.Pool.QueryRow(t.Context(), `
			select state, event_seq from check_states
			where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'k3'
		`, rig.issue, ciJobRepository, eachHeadH1).Scan(&state, &seq)
		if err != nil || state != "yes" || seq != 0 {
			t.Fatalf("k3 at H1 after the failed read = %q at sequence %d (%v); want the unchanged unpublished pass", state, seq, err)
		}
	})
	t.Run("a mark another process left", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		settleOwed(t, rig)
		_, loop := startIdleHubbedLoop(t, rig)
		var due time.Time
		processBefore, dbBefore := time.Now(), databaseNow(t, rig.database.Pool)
		if err := rig.database.Pool.QueryRow(testwait.Context(t), `
			insert into check_states_owed (issue_key, due_at, failures) values ($1, now() + interval '5 minutes', 1)
			returning due_at`, rig.issue).Scan(&due); err != nil {
			t.Fatalf("leave a mark of %s due 5 minutes on: %v", rig.issue, err)
		}
		deadline(t, rig, loop, "the loop's timer after another process left a mark for later", due, processBefore, dbBefore)
	})
	t.Run("an earlier mark while a later one's timer stands", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		settleOwed(t, rig)
		_, loop := startIdleHubbedLoop(t, rig)
		leave := func(what string, in time.Duration) time.Time {
			t.Helper()
			var due time.Time
			processBefore, dbBefore := time.Now(), databaseNow(t, rig.database.Pool)
			if err := rig.database.Pool.QueryRow(testwait.Context(t), `
				insert into check_states_owed (issue_key, due_at, failures) values ($1, now() + make_interval(secs => $2), 1)
				returning due_at`, rig.issue, in.Seconds()).Scan(&due); err != nil {
				t.Fatalf("leave a mark of %s due %s on: %v", rig.issue, in, err)
			}
			deadline(t, rig, loop, what, due, processBefore, dbBefore)
			return due
		}
		later := leave("the loop's timer for the mark due 10 minutes on", 10*time.Minute)
		earlier := leave("the loop's timer once a mark due 5 minutes on is left beside it", 5*time.Minute)
		if !earlier.Before(later) {
			t.Fatalf("the second mark is due at %s and the first at %s, want the second first", earlier, later)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestAMarkThatFallsDueWhileAPassRunsEarnsTheNextPass(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	second := rig.fileIssue(t, "A second issue")
	settleOwed(t, rig)
	rig.exec(t, `insert into check_states_owed (issue_key, due_at) values ($1, now() + interval '1 hour')`, second)
	rig.owe(t, rig.issue)
	rig.settler.hooks.afterCompute = func(issue string) {
		if issue == rig.issue {
			rig.exec(t, `update check_states_owed set due_at = now() - interval '1 millisecond' where issue_key = $1`, second)
		}
	}
	next := rig.settler.pass(poolguard.WithTransactionTracking(t.Context()))
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("the pass left %d marks of %s, want its settle to have deleted them", left, rig.issue)
	}
	if due := dueMarksHeld(t, rig.database, second); due != 1 {
		t.Fatalf("%s holds %d due marks after the pass, want the one that fell due while it ran", second, due)
	}
	if next.IsZero() || next.After(time.Now()) {
		t.Fatalf("the pass answers its next pass at %v, want no later than now: a mark of %s fell due while it ran", next, second)
	}
}

// If this test fails because it is brittle, delete it.
func TestAPassPublishesTheStateAWithholdingReleaseStoredWhileItHeldTheIssuesLease(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	seqs := storedSeqs(t, rig, eachHeadH1)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
	if due := dueMarksHeld(t, rig.database, rig.issue); due == 0 {
		t.Fatalf("the tester's fail left no due mark of %s", rig.issue)
	}
	leases, err := rig.callers.For("a settle of a release that withholds the event")
	if err != nil {
		t.Fatalf("reserve the withholding settle's lease connection: %v", err)
	}
	after := lastEventID(t, rig.database)
	var next time.Time
	held := duty.Exclusive(ctx, nil, leases, checkStatesLeasePrefix+rig.issue, time.Time{}, 0, func(context.Context) {
		rig.exec(t, `update check_states set state = 'no', reason = 'fail', roles = '{tester}', event_seq = 0
			where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'k1'`, rig.issue, ciJobRepository, eachHeadH1)
		rig.exec(t, `delete from check_states_owed where issue_key = $1`, rig.issue)
		next = rig.settler.pass(ctx)
	})
	if !held {
		t.Fatalf("the withholding settle did not take the lease of %s", rig.issue)
	}
	if next.IsZero() || time.Until(next) > checkStatesTestSchedule.minGap {
		t.Fatalf("the pass made while another process held the lease of %s answers its next pass at %v, want no later than %s on", rig.issue, next, checkStatesTestSchedule.minGap)
	}
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Fatalf("the pass made while another process held the lease of %s published %v, want nothing", rig.issue, eventLines(events))
	}
	rig.settler.pass(ctx)
	published := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the pass after the lease was given back", published, stateWant{"k1", eachHeadH1, "no", "fail"})
	seqs["k1"] = published[0].Seq
	wantStoredSeqs(t, "after the pass", rig, eachHeadH1, seqs)
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("the pass left %d marks of %s, want none", left, rig.issue)
	}
}

type countingCIReader struct {
	reader cievents.Reader
	reads  atomic.Int32
}

func (c *countingCIReader) Read(ctx context.Context, repo, sha string) (cievents.Head, error) {
	c.reads.Add(1)
	return c.reader.Read(ctx, repo, sha)
}

func TestTheSettlerReadsNoCIRecordWithoutAMark(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	counting := &countingCIReader{reader: cievents.StoreReader{Queryer: rig.database.Pool}}
	rig.settler.evidence = counting
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEventSet(t, "#70 at H1", settleOwed(t, rig),
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"}, stateWant{"k3", eachHeadH1, "yes", ""})
	if reads := counting.reads.Load(); reads == 0 {
		t.Fatal("the settle of #70 read no CI record, want the record of H1")
	}
	counting.reads.Store(0)
	ctx := poolguard.WithTransactionTracking(t.Context())
	for range 10 {
		rig.settler.pass(ctx)
	}
	if reads := counting.reads.Load(); reads != 0 {
		t.Fatalf("ten passes with no mark read %d CI records, want none", reads)
	}
}

func TestASettleOfAHolderThatLostItsLeaseStoresNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		noMark              bool
		endState, endReason string
	}{
		{"a round with a mark", false, "no", "no_result"},
		{"a round with no mark", true, "yes", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesTwoChecks)
			a, b := rig.settler, rig.newSettler(t, "check states of a second process")
			settleOwedBy(t, rig.database, b)
			ctx := poolguard.WithTransactionTracking(t.Context())
			writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
			settleBy(t, rig, b)
			wantK1 := func(step, state, reason string) {
				t.Helper()
				if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); !held || row.state != state || row.reason != reason {
					t.Fatalf("%s: k1 at H1 is %s/%s (held %v), want %s/%s", step, row.state, row.reason, held, state, reason)
				}
			}

			var change string
			if row.noMark {
				rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1 and check_block_id = 'k1'`, rig.issue)
			} else {
				change = eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
			}
			holdA := newHoldOnce(t)
			a.hooks.afterCompute = holdA.hook
			a.schedule.rounds = 1
			settled := make(chan [3]bool, 1)
			go func() {
				ran, failed, owed := a.settle(ctx, rig.issue)
				settled <- [3]bool{ran, failed, owed}
			}()
			holdA.await(t, "A's settle")
			dutytest.LoseLease(t, rig.database.Pool, checkStatesLeasePrefix+rig.issue)
			if row.noMark {
				eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
			} else if retracted := retractAsPerson(t, rig.handler, change, "Writer 2 retracts the pass."); retracted.Code != http.StatusCreated {
				t.Fatalf("writer 2's retraction: status=%d body=%s", retracted.Code, retracted.Body.String())
			}
			settleBy(t, rig, b)
			wantK1("after B's settle", row.endState, row.endReason)

			after := lastEventID(t, rig.database)
			serial, err := checkStatesSerial(ctx, rig.database.Pool, rig.issue)
			if err != nil {
				t.Fatal(err)
			}
			holdA.release()
			if outcome := testwait.Receive(t, "A's settle", settled); outcome != [3]bool{false, true, false} {
				t.Fatalf("A's settle answered ran, failed, owed = %v, want a settle its refused commit ended", outcome)
			}
			if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
				t.Fatalf("A's refused settle published %v, want nothing", eventLines(events))
			}
			if now, err := checkStatesSerial(ctx, rig.database.Pool, rig.issue); err != nil || now != serial {
				t.Fatalf("A's refused settle left the serial at %d (%v), want %d", now, err, serial)
			}
			wantK1("at the end", row.endState, row.endReason)
			if marks := marksHeld(t, rig.database, rig.issue); len(marks) != 0 {
				t.Fatalf("%d marks of %s are left, want none", len(marks), rig.issue)
			}
		})
	}
}

func TestASettleThatLosesItsLeaseWritesNothingMoreOfAHeadsRow(t *testing.T) {
	t.Parallel()
	const headAsked = `update pull_request_heads set ci_read_whole_sha = head_sha where repo = $1 and number = 70`
	for _, row := range []struct {
		name, column     string
		suiteFacts       bool
		asked            bool
		lostAfterCompute bool
	}{
		{"when its CI record expires", "ci_record_expires_at", true, false, true},
		{"a request for a whole read", "ci_read_whole_sha", false, false, false},
		{"the clear of a request", "ci_read_whole_sha", true, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
			owner, name := ciSettlementOwner, ciSettlementName
			rig.listener.actionsRun(owner, name, 70, eachHeadH1, checkStatesJob, 901, 501, "completed", "success", ciRunStartedAt, ciRunCompletedAt)
			if row.suiteFacts {
				rig.listener.workflowRun(owner, name, 70, eachHeadH1, 501, ciWorkflowPath, "pull_request", 7501, 1, ciAttemptStartedAt)
			}
			writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
			if row.asked {
				rig.exec(t, headAsked, ciJobRepository)
			}
			held := func() string {
				t.Helper()
				var value string
				if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(`+row.column+`::text, '') from pull_request_heads
					where repo = $1 and number = 70`, ciJobRepository).Scan(&value); err != nil {
					t.Fatal(err)
				}
				return value
			}
			before, lease := held(), checkStatesLeasePrefix+rig.issue
			if row.lostAfterCompute {
				rig.settler.hooks.afterCompute = func(string) {
					if _, err := duty.AdvanceGeneration(t.Context(), rig.database.Pool, lease); err != nil {
						t.Error(err)
					}
				}
			} else {
				rig.exec(t, `create function lose_lease() returns trigger language plpgsql as $$ begin
					update duty_lease_generations set generation = generation + 1 where name = tg_argv[0]; return null; end $$`)
				rig.exec(t, `create trigger lose_lease after update of ci_record_expires_at on pull_request_heads
					for each row execute function lose_lease('`+lease+`')`)
			}
			if _, failed, _ := rig.settler.settle(poolguard.WithTransactionTracking(t.Context()), rig.issue); !failed {
				t.Fatal("the settle that lost its lease did not fail")
			}
			if after := held(); after != before {
				t.Fatalf("the settle that lost its lease moved %s from %q to %q", row.column, before, after)
			}

			rig.exec(t, `drop trigger if exists lose_lease on pull_request_heads`)
			rig.owe(t, rig.issue)
			settleBy(t, rig, rig.newSettler(t, "check states of a second process"))
			if after := held(); after == before {
				t.Fatalf("the next holder's settle left %s at %q, want it moved", row.column, before)
			}
		})
	}
}

func TestTheSettlerReadsNoCIRecordWithoutAMarkInLegacyMode(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
	owner, name, _ := strings.Cut(ciJobRepository, "/")
	rig.listener.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", time.Now().UTC().Format(time.RFC3339))
	counting := &countingCIRecords{records: rig.listener.reader}
	rig.settler.ciRecords = counting
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEventSet(t, "#70 at H1", settleOwed(t, rig),
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"}, stateWant{"k3", eachHeadH1, "yes", ""})
	if reads := counting.reads.Load(); reads == 0 {
		t.Fatal("the settle of #70 read no CI record, want the record of H1")
	}
	counting.reads.Store(0)
	ctx := poolguard.WithTransactionTracking(t.Context())
	for range 10 {
		rig.settler.pass(ctx)
	}
	if reads := counting.reads.Load(); reads != 0 {
		t.Fatalf("ten passes with no mark read %d CI records, want none", reads)
	}
}
