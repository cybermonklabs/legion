package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// fenceOrderGate holds a transport at a fact of the run, never for a wall-clock interval.
// Every caller opens its gates on return, before the calls' cleanup joins their goroutines.
type fenceOrderGate struct {
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

func newFenceOrderGate() *fenceOrderGate {
	return &fenceOrderGate{reached: make(chan struct{}), release: make(chan struct{})}
}

func (g *fenceOrderGate) hold(ctx context.Context) error {
	close(g.reached)
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *fenceOrderGate) open() { g.once.Do(func() { close(g.release) }) }

type fenceOrderAnswer struct {
	written dispatch.Issue
	err     error
}

// fenceOrderCaller holds the original route before its real keyed send and after its real
// answer. Losing that answer leaves recovery to the actual Dispatch event, as a broken connection
// does. The route's reservation and in-flight registration are the route's own.
type fenceOrderCaller struct {
	dispatch.Client
	before, after *fenceOrderGate
	entered       chan string
	answered      chan fenceOrderAnswer
}

func (d *fenceOrderCaller) SetStatusAtKeyed(ctx context.Context, reading dispatch.Issue, status, key string) (dispatch.Issue, error) {
	d.entered <- key
	if err := d.before.hold(ctx); err != nil {
		return dispatch.Issue{}, err
	}
	written, err := d.Client.SetStatusAtKeyed(ctx, reading, status, key)
	d.answered <- fenceOrderAnswer{written: written, err: err}
	if waitErr := d.after.hold(ctx); waitErr != nil {
		return dispatch.Issue{}, waitErr
	}
	if err == nil {
		return dispatch.Issue{}, errors.New("the original status answer was lost after Dispatch committed")
	}
	return written, err
}

// fenceOrderWriter holds the conflicting writer's real first reading. That reading can become
// stale while the original status commits, without inventing a Dispatch response. After the real
// fence commits, its next read fails at the transport: the proof stops at the fence, before the
// conflicting writer can make an unrelated status write of its own.
type fenceOrderWriter struct {
	dispatch.Client
	reading      *fenceOrderGate
	readOnce     sync.Once
	fenced       atomic.Bool
	messages     chan string
	statusWrites atomic.Int64
}

var errFenceOrderRead = errors.New("the connection ended on the conflicting writer's read after its fence")

func (d *fenceOrderWriter) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if d.fenced.Load() {
		return dispatch.Issue{}, errFenceOrderRead
	}
	read, err := d.Client.IssueRow(ctx, key)
	if err == nil && key == mnwChild {
		d.readOnce.Do(func() { err = d.reading.hold(ctx) })
	}
	return read, err
}

func (d *fenceOrderWriter) PostMessage(ctx context.Context, key, body, idempotencyKey string) error {
	if err := d.Client.PostMessage(ctx, key, body, idempotencyKey); err != nil {
		return err
	}
	d.fenced.Store(true)
	d.messages <- body
	return nil
}

func (d *fenceOrderWriter) SetStatusAt(ctx context.Context, read dispatch.Issue, status string) (dispatch.Issue, error) {
	d.statusWrites.Add(1)
	return d.Client.SetStatusAt(ctx, read, status)
}

func (d *fenceOrderWriter) SetAcceptanceStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	d.statusWrites.Add(1)
	return d.Client.SetAcceptanceStatus(ctx, write)
}

// fenceOrderActive holds a daemon writer after it reserved its reading but before its actual
// status request is sent. The outbox and acceptance paths, not the test, register that operation.
type fenceOrderActive struct {
	dispatch.Client
	before  *fenceOrderGate
	entered chan string
	once    sync.Once
}

func (d *fenceOrderActive) hold(ctx context.Context, key string) error {
	var err error
	d.once.Do(func() {
		d.entered <- key
		err = d.before.hold(ctx)
	})
	return err
}

func (d *fenceOrderActive) SetStatusAt(ctx context.Context, read dispatch.Issue, status string) (dispatch.Issue, error) {
	if err := d.hold(ctx, ""); err != nil {
		return dispatch.Issue{}, err
	}
	return d.Client.SetStatusAt(ctx, read, status)
}

func (d *fenceOrderActive) SetAcceptanceStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	if err := d.hold(ctx, write.Key); err != nil {
		return dispatch.Issue{}, err
	}
	return d.Client.SetAcceptanceStatus(ctx, write)
}

type fenceOrderHTTP struct {
	done   chan *httptest.ResponseRecorder
	answer *httptest.ResponseRecorder
}

func startFenceOrderHTTP(t *testing.T, handler http.Handler, path string, fields map[string]any) *fenceOrderHTTP {
	t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	call := &fenceOrderHTTP{done: make(chan *httptest.ResponseRecorder, 1)}
	t.Cleanup(func() { call.finish(t) })
	go func() {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, bytes.NewReader(body)))
		call.done <- answer
	}()
	return call
}

func (c *fenceOrderHTTP) finish(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	if c.answer == nil {
		c.answer = testwait.Receive(t, "the fence-order route to finish", c.done)
	}
	return c.answer
}

// receiveBeforeAnswer is gate's value, or the test's failure naming call's answer where the route
// answered before it reached gate. An answer taken here is cached for the route's cleanup and put
// back on call.done, whose one slot it emptied, for a cleanup that runs after this wait gave up.
func receiveBeforeAnswer[G any](t *testing.T, what string, gate <-chan G, call *fenceOrderHTTP) G {
	t.Helper()
	type first struct {
		gate   G
		answer *httptest.ResponseRecorder
	}
	raced := make(chan first, 1)
	go func() {
		select {
		case got := <-gate:
			raced <- first{gate: got}
		case answer := <-call.done:
			call.done <- answer
			raced <- first{answer: answer}
		}
	}()
	got := testwait.Receive(t, what, raced)
	if got.answer != nil {
		call.answer = got.answer
		t.Fatalf("%s: the route answered first, %d %s", what, got.answer.Code, got.answer.Body)
	}
	return got.gate
}

func fenceOrderAPI(r *causalRig, client dispatch.Client) http.Handler {
	return api.NewServer("127.0.0.1", 0, api.Options{Project: mnwToken, DispatchProject: mnwProject,
		Steps: config.DesignGateRootIssues.Steps(), Supervisor: r.sup, Grants: r.grants, Pool: r.pool, Record: r.records,
		Handlers: r.handlers, Dispatch: client, Acceptance: r.engine, PrepareRepository: r.w.prepareObserved, Log: quietLogger(),
	}).Handler
}

func startFenceOrderStatus(t *testing.T, r *causalRig, client dispatch.Client, sequence int64) *fenceOrderHTTP {
	t.Helper()
	grant, err := r.grants.MintController("ses-fence-order-controller", 1)
	if err != nil {
		t.Fatal(err)
	}
	return startFenceOrderHTTP(t, fenceOrderAPI(r, client), "/legion/v1/issues/status", map[string]any{
		"grantId": grant.ID, "issue": mnwChild, "status": "todo", "expectedSequence": sequence,
	})
}

func startFenceOrderAcceptance(t *testing.T, r *causalRig, client dispatch.Client) *fenceOrderHTTP {
	t.Helper()
	grant, err := r.grants.Mint(r.architect)
	if err != nil {
		t.Fatal(err)
	}
	return startFenceOrderHTTP(t, fenceOrderAPI(r, client), "/legion/v1/signoff", map[string]any{
		"grantId": grant.ID, "issue": mnwChild,
	})
}

// enqueueFenceOrderStatus uses a triage label handover so the outbox reaches its writer even
// though the daemon's record of the issue is closed.
func enqueueFenceOrderStatus(t *testing.T, r *causalRig) int64 {
	t.Helper()
	var id int64
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = r.records.EnqueueID(ctx, tx, mustOutboxRow(t, mnwChild, record.PersonHandoverStatusWrite("todo", "triage"), r.clock()))
		return err
	})
	return id
}

func fenceOrderRequests(t *testing.T, r *causalRig) []string {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select to_jsonb(defects)::text from defects where issue = $1 and kind = 'request' order by id`, mnwChild)
	if err != nil {
		t.Fatal(err)
	}
	requests, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return requests
}

// newFenceOrderRig starts with the daemon's closed, merged record for the outbox proof. Dispatch
// shows triage, which is the status a label handover requires. The acceptance proof instead
// accepts a real controller request through the route and its event, and answers the delivery-rank
// read admission asked for (ranked). It then stands that change at its owner's acceptance
// (standAtAcceptance), at a real needs_review reading, with the request still carried. A
// todo there reasserts status; it must not invent a second request (the causal matrix's same
// oracle).
func newFenceOrderRig(t *testing.T, accepting bool) *causalRig {
	t.Helper()
	d, client, rootSeq := causalDispatch(t)
	d.patch(mnwChild, map[string]any{"labels": []string{"legion"}})
	r := newCausalRig(t, d, client, rootSeq, isolatedOutboxPool(t))
	if !accepting {
		// Leave the local record closed: the race still has to recover the controller's
		// next-change request from its real status write and event.
		d.patch(mnwChild, map[string]any{"status": "triage"})
		return r
	}
	initial := r.beginCausalRoute(t, claim.RoleController, causalLanded)
	initial.releaseOnce.Do(func() { close(initial.release) })
	answer := testwait.Receive(t, "the initial controller request to be accepted", initial.done)
	initial.finished, initial.ownApplied = true, true
	if answer.Code != http.StatusOK || initial.echo == nil {
		t.Fatalf("the initial request = %d %s, event %+v; want its accepted real status write", answer.Code, answer.Body, initial.echo)
	}
	r.consumerApply(t, *initial.echo)
	initial.echoApplied = true
	// This synchronous rig has no timer to pay admission's pass before the rank read.
	settleOwedPasses(t, r.pool, r.handlers...)
	r.ranked()
	r.started(mnwChild, 2, claim.RoleController)
	sequence := d.patch(mnwChild, map[string]any{"status": "needs_review"})
	standAtAcceptance(t, r, sequence)
	return r
}

// standAtAcceptance stands the child's started change at its owner's acceptance as the workflow's
// move from reviewing leaves it: every earlier run ended and the acceptance's own run open under
// the owning architect (startNamedStep), the plan's one task running at the acceptance step
// (moveTask), and the issue at accepting with needs_review at sequence (putScope). A sign-off is
// judged on the task's scope, which stands where the task's plan row puts it (record.StandingOfTask),
// so the issue's phase column alone leaves the task at the first step its start wrote.
func standAtAcceptance(t *testing.T, r *causalRig, sequence int64) {
	t.Helper()
	var accepted record.StepPlace
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, mnwChild)
		if err != nil || issue == nil {
			return fmt.Errorf("read the started change of %s: %+v, %v", mnwChild, issue, err)
		}
		stored, err := r.records.Plan(ctx, tx, mnwChild, issue.Generation)
		if err != nil {
			return err
		}
		if stored == nil || len(stored.Tasks) != 1 {
			return fmt.Errorf("the started change of %s at generation %d in %s holds the plan %+v, want the one task its first step wrote",
				mnwChild, issue.Generation, issue.Phase, stored)
		}
		task := stored.Tasks[0]
		merging, _ := stored.MergingTask()
		steps := stored.Steps[task.Task]
		place, placed := record.PlaceOn(record.Line(steps, task.Task == merging), phase.Accepting)
		step, stepped := record.StepAt(steps, place)
		if !placed || !stepped {
			return fmt.Errorf("task %s of %s walks the steps %+v, with no acceptance step", task.Task, mnwChild, steps)
		}
		open, err := r.records.OpenRuns(ctx, tx, []string{mnwChild})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, ended, err := r.records.EndRun(ctx, tx, run.Ref, ""); err != nil || !ended {
				return fmt.Errorf("end the run %+v of %s before its acceptance: ended %t, %v", run, mnwChild, ended, err)
			}
		}
		at := record.StepPlace{Task: task.Task, Kind: record.PlaceStep, Place: place.Position}
		accepted = at
		started := r.clock().Truncate(time.Microsecond)
		if _, err := r.records.StartRun(ctx, tx, task.ID, place, record.RunStart{Claim: r.owner, StartedAt: started,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(mnwChild, issue.Generation, at, ref.Starts()), Task: at.Task, Step: at.Place, Kind: at.Kind,
					Role: step.Role, Type: string(step.Type), Agent: string(r.owner), Generation: issue.Generation, StartedAt: &started}
			}}); err != nil {
			return err
		}
		if err := r.records.MoveTask(ctx, tx, task.ID, place, record.TaskRunning); err != nil {
			return err
		}
		issue.Phase, issue.Hold, issue.Status, issue.DispatchStatus = phase.Accepting, nil, "needs_review", "needs_review"
		issue.LastDispatchSeq = sequence
		return r.records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.Accepting})
	})
	var standing phase.Phase
	var open record.Run
	r.read(func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, mnwChild)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s after its move to its acceptance: %+v, %v", mnwChild, issue, err)
		}
		stored, err := r.records.Plan(ctx, tx, mnwChild, issue.Generation)
		if err != nil || stored == nil || len(stored.Tasks) != 1 {
			return fmt.Errorf("read the plan of %s after its move to its acceptance: %+v, %v", mnwChild, stored, err)
		}
		merging, _ := stored.MergingTask()
		task := stored.Tasks[0]
		standing, _ = record.StandingOfTask(*issue, task, record.Line(stored.Steps[task.Task], task.Task == merging))
		var found bool
		open, found, err = r.records.RunOfClaim(ctx, tx, mnwChild, issue.Generation, r.owner)
		if err == nil && (!found || open.Mark != record.RunOpen) {
			return fmt.Errorf("the acceptance run of %s is not open", mnwChild)
		}
		return err
	})
	scoped := r.issue(mnwChild)
	if standing != phase.Accepting || scoped.Phase != phase.Accepting || scoped.Status != "needs_review" || scoped.LastDispatchSeq != sequence ||
		open.Ref.Place() != accepted || open.Ref.Starts() < 1 {
		t.Fatalf("%s after its move to its acceptance: its task stands in %s, the issue in %s, %s at %d, its open run %+v; "+
			"want accepting, needs_review at %d, with the acceptance's run at %+v open", mnwChild, standing, scoped.Phase, scoped.Status,
			scoped.LastDispatchSeq, open, sequence, accepted)
	}
}

// fenceOrderChange is the accepting child's change as standAtAcceptance left it: its one task's
// plan row and its gates, which every later point of the acceptance proof holds it to beside the
// fixed generation, change markers and request (holds).
type fenceOrderChange struct {
	task  record.PlanTask
	gates map[record.DesignStep]string
}

// acceptedChangeOf reads the task and the gates of the child's change 2.
func acceptedChangeOf(t *testing.T, r *causalRig) fenceOrderChange {
	t.Helper()
	change := fenceOrderChange{gates: r.gates(mnwChild)}
	r.read(func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.records.Plan(ctx, tx, mnwChild, 2)
		if err != nil || stored == nil || len(stored.Tasks) != 1 {
			return fmt.Errorf("read the plan of change 2 of %s: %+v, %v", mnwChild, stored, err)
		}
		change.task = stored.Tasks[0]
		return nil
	})
	return change
}

// holds fails the test unless the child still stands on the change the controller's request
// opened: generation 2, accepting, its first next change 2 open, the controller's one request
// carried by 2, and its task and gates as the acceptance left them.
func (c fenceOrderChange) holds(t *testing.T, r *causalRig, when string) {
	t.Helper()
	got := r.issue(mnwChild)
	if got.Generation != 2 || got.NextChange != 2 || got.NextChanges != 1 || got.Phase != phase.Accepting {
		t.Fatalf("%s: %s stands at generation %d in %s with change %d of %d, want generation 2 accepting on its first next change, 2",
			when, mnwChild, got.Generation, got.Phase, got.NextChange, got.NextChanges)
	}
	if requests := r.requests(mnwChild); len(requests) != 1 || requests[0].role != claim.RoleController || requests[0].carriedBy != 2 {
		t.Fatalf("%s: the requests of %s = %+v, want the controller's one request, carried by change 2", when, mnwChild, requests)
	}
	now := acceptedChangeOf(t, r)
	if !reflect.DeepEqual(now.task, c.task) || !maps.Equal(now.gates, c.gates) {
		t.Fatalf("%s: %s's task %+v and gates %v, want them as its acceptance left them, %+v and %v", when, mnwChild, now.task, now.gates, c.task, c.gates)
	}
}

func runFenceOrder(t *testing.T, accepting, statusFirst bool) {
	t.Helper()
	r := newFenceOrderRig(t, accepting)
	reading, err := r.client.IssueRow(r.ctx, mnwChild)
	if err != nil {
		t.Fatal(err)
	}
	requestsBefore := fenceOrderRequests(t, r)
	var change fenceOrderChange
	if accepting {
		change = acceptedChangeOf(t, r)
		change.holds(t, r, "before the original route")
	}
	original := &fenceOrderCaller{Client: r.client, before: newFenceOrderGate(), after: newFenceOrderGate(),
		entered: make(chan string, 1), answered: make(chan fenceOrderAnswer, 1)}
	defer original.before.open()
	defer original.after.open()
	call := startFenceOrderStatus(t, r, original, reading.LastSeq)
	operation := receiveBeforeAnswer[string](t, "the original route to reserve its reading before sending", original.entered, call)
	if !r.pool.InFlight().Active(operation) {
		t.Fatal("the original route is not locally in flight at its reserved reading")
	}
	standing := ownWriteRowsIn(t, r.pool, mnwChild)
	if want := []string{fmt.Sprintf(`(%d,todo,controller,"")`, reading.LastSeq)}; !slices.Equal(standing, want) {
		t.Fatalf("the original reservation = %q, want %q", standing, want)
	}
	writer := &fenceOrderWriter{Client: r.client, reading: newFenceOrderGate(), messages: make(chan string, 1)}
	defer writer.reading.open()
	var acceptance *fenceOrderHTTP
	var outboxDone chan error
	if accepting {
		acceptance = startFenceOrderAcceptance(t, r, writer)
	} else {
		enqueueFenceOrderStatus(t, r)
		r.runner.dispatch = writer
		outboxDone = make(chan error, 1)
		t.Cleanup(func() {
			if outboxDone != nil {
				testwait.Receive(t, "the conflicting outbox turn to finish during cleanup", outboxDone)
			}
		})
		go func() { outboxDone <- r.runner.RunOnce(r.ctx) }()
	}
	if accepting {
		receiveBeforeAnswer[struct{}](t, "the conflicting sign-off to hold its real reading", writer.reading.reached, acceptance)
	} else {
		testwait.Receive(t, "the conflicting writer to hold its real reading", writer.reading.reached)
	}
	var statusAnswer fenceOrderAnswer
	beforeFence := reading
	if statusFirst {
		original.before.open()
		statusAnswer = testwait.Receive(t, "the original status to commit with its answer held", original.answered)
		if statusAnswer.err != nil || statusAnswer.written.LastSeq <= reading.LastSeq || statusAnswer.written.Status != "todo" {
			t.Fatalf("the original status before the fence = %+v, want a real committed todo", statusAnswer)
		}
		beforeFence = statusAnswer.written
	}
	writer.reading.open()
	if accepting {
		answer := acceptance.finish(t)
		if answer.Code != http.StatusBadGateway || !strings.Contains(answer.Body.String(), errFenceOrderRead.Error()) {
			t.Fatalf("the sign-off after its fence = %d %s, want the bounded post-fence read failure", answer.Code, answer.Body)
		}
	} else {
		if err := testwait.Receive(t, "the conflicting outbox turn to finish after its fence", outboxDone); err != nil {
			t.Fatal(err)
		}
		outboxDone = nil
	}
	if !writer.fenced.Load() {
		t.Fatal("the actual conflicting writer never committed a fence")
	}
	body := testwait.Receive(t, "the conflicting writer's committed fence", writer.messages)
	wantFence := (record.OwnWriteAsker{Issue: mnwChild, ReadingSeq: reading.LastSeq, Status: "todo", Requester: claim.RoleController, Operation: operation}).Fence()
	if body != wantFence || writer.statusWrites.Load() != 0 {
		t.Fatalf("the conflicting writer posted %q and sent %d status writes, want only %q", body, writer.statusWrites.Load(), wantFence)
	}
	if !r.pool.InFlight().Active(operation) {
		t.Fatal("the fence was not committed while the original caller remained locally in flight")
	}
	if got := ownWriteRowsIn(t, r.pool, mnwChild); !slices.Equal(got, standing) {
		t.Fatalf("the fence changed the original reservation from %q to %q", standing, got)
	}
	if got := fenceOrderRequests(t, r); !slices.Equal(got, requestsBefore) {
		t.Fatalf("the fence created or finished a request: before %q, after %q", requestsBefore, got)
	}
	afterFence, err := r.client.IssueRow(r.ctx, mnwChild)
	if err != nil || afterFence.LastSeq != beforeFence.LastSeq+1 || afterFence.Status != beforeFence.Status {
		t.Fatalf("the issue after the fence = %+v, %v; want only sequence +1 from %+v", afterFence, err, beforeFence)
	}
	fenceEvents := loggedEventsAfter(t, r.client, mnwChild, beforeFence.LastSeq)
	if len(fenceEvents) != 1 || fenceEvents[0].kind != "message.created" || len(issueFactsOf(fenceEvents)) != 0 {
		t.Fatalf("the fence events = %+v, want only a real message and no status fact", fenceEvents)
	}
	if !statusFirst {
		original.before.open()
		statusAnswer = testwait.Receive(t, "Dispatch to refuse the original request after the fence", original.answered)
		var refusal *dispatch.Error
		if !errors.As(statusAnswer.err, &refusal) || refusal.Code != "ISSUE_CHANGED" || dispatch.VerdictOf(statusAnswer.err) != dispatch.Refused {
			t.Fatalf("the original request at its original sequence after the fence = %v, want Dispatch's keyed ISSUE_CHANGED", statusAnswer.err)
		}
	}
	original.after.open()
	answer := call.finish(t)
	wantCode := http.StatusConflict
	if statusFirst {
		wantCode = http.StatusBadGateway
	}
	if answer.Code != wantCode || r.pool.InFlight().Active(operation) {
		t.Fatalf("the original route = %d %s, in flight %v; want %d and its registration released", answer.Code, answer.Body, r.pool.InFlight().Active(operation), wantCode)
	}
	if accepting {
		change.holds(t, r, "after the original route answered")
	}
	events := loggedEventsAfter(t, r.client, mnwChild, reading.LastSeq)
	statusEvents := issueFactsOf(events)
	if statusFirst {
		if len(statusEvents) != 1 || statusEvents[0].Seq != statusAnswer.written.LastSeq || !statusEvents[0].DaemonActor || statusEvents[0].Requester != "" {
			t.Fatalf("the committed route's events = %+v, want its one actual daemon event, still unattributed", statusEvents)
		}
		r.consumerApply(t, statusEvents[0])
		if accepting {
			change.holds(t, r, "after the original write's event")
			var reasserts int
			if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'dispatch_status'
				and payload->>'kind' = $2 and payload->>'status' = 'needs_review'`, mnwChild, string(record.ReassertStatusRow)).Scan(&reasserts); err != nil {
				t.Fatal(err)
			}
			if reasserts != 1 {
				t.Fatalf("the original todo on the accepting change queued %d re-assertions of needs_review, want one", reasserts)
			}
		}
		if !accepting {
			r.started(mnwChild, 2, claim.RoleController)
			var open []record.Defect
			r.read(func(ctx context.Context, tx pgx.Tx) error {
				var err error
				open, err = r.records.OpenDefects(ctx, tx, mnwChild)
				return err
			})
			if len(open) != 1 || open[0].Kind != record.DefectKindRequest || open[0].Role != claim.RoleController || open[0].Person != "" {
				t.Fatalf("the recovered requests = %+v, want exactly one open request of the original controller, naming no person", open)
			}
			requestsBefore = fenceOrderRequests(t, r)
			if len(requestsBefore) != 1 {
				t.Fatalf("the original committed request recovered %d total request rows, want exactly one", len(requestsBefore))
			}
		}
	} else if len(statusEvents) != 0 {
		t.Fatalf("the original request refused after the fence left status events %+v, want none", statusEvents)
	}
	// Deliver only what Dispatch really committed. In the first ordering the message is delivered
	// after the accepted request exists, so this also proves it cannot finish that request.
	for _, event := range fenceEvents {
		if event.fact != nil {
			r.apply("dispatch-fence", event.fact)
		}
	}
	if accepting {
		change.holds(t, r, "after the fence's delivery")
	}
	if got := fenceOrderRequests(t, r); !slices.Equal(got, requestsBefore) {
		t.Fatalf("the original event or the fence's delivery created or finished a request: before %q, after %q", requestsBefore, got)
	}
	if left := ownWriteRowsIn(t, r.pool, mnwChild); len(left) != 0 {
		t.Fatalf("the original write left reservations %q after its real event or keyed refusal settled it", left)
	}
	if after, err := r.client.IssueRow(r.ctx, mnwChild); err != nil || after.LastSeq != afterFence.LastSeq || after.Status != afterFence.Status {
		t.Fatalf("the released original request changed Dispatch past its fence: %+v, %v; want %+v", after, err, afterFence)
	}
}

func TestAnOutboxFenceOrdersAnInFlightRouteAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	t.Run("status-commits-before-fence", func(t *testing.T) { runFenceOrder(t, false, true) })
	t.Run("fence-commits-before-status", func(t *testing.T) { runFenceOrder(t, false, false) })
}

func TestAnAcceptanceFenceOrdersAnInFlightRouteAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	t.Run("status-commits-before-fence", func(t *testing.T) { runFenceOrder(t, true, true) })
	t.Run("fence-commits-before-status", func(t *testing.T) { runFenceOrder(t, true, false) })
}

// The refused-route bound also protects writes with no requester: each actual writer is held
// unsent at the reservation it recorded. The competing route must leave it unfenced, and after
// release the real outbox/acceptance status request must still commit at its original sequence.
func TestARefusedRouteLeavesActiveDaemonWritersUnfencedAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	for _, accepting := range []bool{false, true} {
		name := "outbox"
		if accepting {
			name = "acceptance"
		}
		t.Run(name, func(t *testing.T) {
			r := newFenceOrderRig(t, accepting)
			reading, err := r.client.IssueRow(r.ctx, mnwChild)
			if err != nil {
				t.Fatal(err)
			}
			requestsBefore := fenceOrderRequests(t, r)
			active := &fenceOrderActive{Client: r.client, before: newFenceOrderGate(), entered: make(chan string, 1)}
			defer active.before.open()
			var acceptance *fenceOrderHTTP
			var outboxDone chan error
			var operation string
			if accepting {
				acceptance = startFenceOrderAcceptance(t, r, active)
			} else {
				id := enqueueFenceOrderStatus(t, r)
				operation = fmt.Sprintf("legion:outbox:%d", id)
				r.runner.dispatch = active
				outboxDone = make(chan error, 1)
				t.Cleanup(func() {
					if outboxDone != nil {
						testwait.Receive(t, "the active outbox turn to finish during cleanup", outboxDone)
					}
				})
				go func() { outboxDone <- r.runner.RunOnce(r.ctx) }()
			}
			if accepting {
				operation = receiveBeforeAnswer[string](t, "the sign-off to reserve its reading and reach its unsent request", active.entered, acceptance)
			} else {
				testwait.Receive(t, "the daemon writer to reserve its reading and reach its unsent request", active.entered)
			}
			standing := ownWriteRowsIn(t, r.pool, mnwChild)
			status := "todo"
			if accepting {
				status = "retro"
			}
			if want := []string{fmt.Sprintf(`(%d,%s,"","")`, reading.LastSeq, status)}; !slices.Equal(standing, want) {
				t.Fatalf("the active %s reservation = %q, want %q", name, standing, want)
			}
			refused := r.beginCausalRoute(t, record.RequesterPerson, causalLanded)
			if !refused.finished || len(refused.remote.keys) != 0 || refused.own != nil || refused.echo != nil || refused.request != nil {
				t.Fatalf("the refused route = %+v, want 409 with no status request, own fact, event or request", refused)
			}
			if after, err := r.client.IssueRow(r.ctx, mnwChild); err != nil || after.LastSeq != reading.LastSeq || after.Status != reading.Status {
				t.Fatalf("the refused route fenced the active %s writer: %+v, %v; want %+v", name, after, err, reading)
			}
			if events := loggedEventsAfter(t, r.client, mnwChild, reading.LastSeq); len(events) != 0 {
				t.Fatalf("the refused route left events %+v while the %s writer was active, want none", events, name)
			}
			if got := ownWriteRowsIn(t, r.pool, mnwChild); !slices.Equal(got, standing) {
				t.Fatalf("the refused route changed the active %s reservation from %q to %q", name, standing, got)
			}
			if got := fenceOrderRequests(t, r); !slices.Equal(got, requestsBefore) {
				t.Fatalf("the refused route changed requests from %q to %q", requestsBefore, got)
			}
			if operation == "" || !r.pool.InFlight().Active(operation) {
				t.Fatalf("the %s writer's operation %q is not locally in flight", name, operation)
			}
			active.before.open()
			if accepting {
				if answer := acceptance.finish(t); answer.Code != http.StatusOK {
					t.Fatalf("the unfenced sign-off = %d %s, want 200", answer.Code, answer.Body)
				}
			} else {
				if err := testwait.Receive(t, "the unfenced outbox turn to finish", outboxDone); err != nil {
					t.Fatal(err)
				}
				outboxDone = nil
			}
			if r.pool.InFlight().Active(operation) {
				t.Fatalf("the finished %s operation %q is still registered in flight", name, operation)
			}
			events := loggedEventsAfter(t, r.client, mnwChild, reading.LastSeq)
			facts := issueFactsOf(events)
			if len(events) != 1 || len(facts) != 1 || !facts[0].DaemonActor || facts[0].Status != status || facts[0].Seq != reading.LastSeq+1 {
				t.Fatalf("the released %s writer's events = %+v, want its one real %s write at the original reading and no fence", name, events, status)
			}
		})
	}
}
