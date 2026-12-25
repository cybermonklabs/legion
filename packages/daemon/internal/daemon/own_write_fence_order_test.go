package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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

func (d *fenceOrderWriter) PostComment(ctx context.Context, key, body, idempotencyKey string) error {
	if err := d.Client.PostComment(ctx, key, body, idempotencyKey); err != nil {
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

type fenceOrderActive struct {
	dispatch.Client
	before  *fenceOrderGate
	entered chan struct{}
	once    sync.Once
}

func (d *fenceOrderActive) hold(ctx context.Context) error {
	var err error
	d.once.Do(func() {
		d.entered <- struct{}{}
		err = d.before.hold(ctx)
	})
	return err
}

func (d *fenceOrderActive) SetStatusAt(ctx context.Context, read dispatch.Issue, status string) (dispatch.Issue, error) {
	if err := d.hold(ctx); err != nil {
		return dispatch.Issue{}, err
	}
	return d.Client.SetStatusAt(ctx, read, status)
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

func enqueueFenceOrderStatus(t *testing.T, r *causalRig, observed string) int64 {
	t.Helper()
	var id int64
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = r.records.EnqueueID(ctx, tx, mustOutboxRow(t, mnwChild, record.PersonHandoverStatusWrite("todo", observed), r.clock()))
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

func newFenceOrderRig(t *testing.T) *causalRig {
	t.Helper()
	d, client, rootSeq := causalDispatch(t)
	d.patch(mnwChild, map[string]any{"labels": []string{"legion"}})
	return newCausalRig(t, d, client, rootSeq, isolatedOutboxPool(t))
}

func runFenceOrder(t *testing.T, statusFirst bool) {
	t.Helper()
	r := newFenceOrderRig(t)
	reading, err := r.client.IssueRow(r.ctx, mnwChild)
	if err != nil {
		t.Fatal(err)
	}
	requestsBefore := fenceOrderRequests(t, r)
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
	enqueueFenceOrderStatus(t, r, reading.Status)
	r.runner.dispatch = writer
	outboxDone := make(chan error, 1)
	t.Cleanup(func() {
		if outboxDone != nil {
			testwait.Receive(t, "the conflicting outbox turn to finish during cleanup", outboxDone)
		}
	})
	go func() { outboxDone <- r.runner.RunOnce(r.ctx) }()
	testwait.Receive(t, "the conflicting writer to hold its real reading", writer.reading.reached)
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
	if err := testwait.Receive(t, "the conflicting outbox turn to finish after its fence", outboxDone); err != nil {
		t.Fatal(err)
	}
	outboxDone = nil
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
	if len(fenceEvents) != 1 || fenceEvents[0].kind != "comment.created" || len(issueFactsOf(fenceEvents)) != 0 {
		t.Fatalf("the fence events = %+v, want only a real comment and no status fact", fenceEvents)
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
	events := loggedEventsAfter(t, r.client, mnwChild, reading.LastSeq)
	statusEvents := issueFactsOf(events)
	if statusFirst {
		if len(statusEvents) != 1 || statusEvents[0].Seq != statusAnswer.written.LastSeq || !statusEvents[0].DaemonActor || statusEvents[0].Requester != "" {
			t.Fatalf("the committed route's events = %+v, want its one actual daemon event, still unattributed", statusEvents)
		}
		r.consumerApply(t, statusEvents[0])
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
	} else if len(statusEvents) != 0 {
		t.Fatalf("the original request refused after the fence left status events %+v, want none", statusEvents)
	}
	for _, event := range fenceEvents {
		if event.fact != nil {
			r.apply("dispatch-fence", event.fact)
		}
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
	t.Run("status-commits-before-fence", func(t *testing.T) { runFenceOrder(t, true) })
	t.Run("fence-commits-before-status", func(t *testing.T) { runFenceOrder(t, false) })
}

func TestARefusedRouteLeavesAnActiveOutboxWriterUnfencedAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	r := newFenceOrderRig(t)
	reading, err := r.client.IssueRow(r.ctx, mnwChild)
	if err != nil {
		t.Fatal(err)
	}
	requestsBefore := fenceOrderRequests(t, r)
	active := &fenceOrderActive{Client: r.client, before: newFenceOrderGate(), entered: make(chan struct{}, 1)}
	defer active.before.open()
	id := enqueueFenceOrderStatus(t, r, reading.Status)
	operation := fmt.Sprintf("legion:outbox:%d", id)
	r.runner.dispatch = active
	outboxDone := make(chan error, 1)
	t.Cleanup(func() {
		if outboxDone != nil {
			testwait.Receive(t, "the active outbox turn to finish during cleanup", outboxDone)
		}
	})
	go func() { outboxDone <- r.runner.RunOnce(r.ctx) }()
	testwait.Receive(t, "the daemon writer to reserve its reading and reach its unsent request", active.entered)
	standing := ownWriteRowsIn(t, r.pool, mnwChild)
	if want := []string{fmt.Sprintf(`(%d,todo,"","")`, reading.LastSeq)}; !slices.Equal(standing, want) {
		t.Fatalf("the active outbox reservation = %q, want %q", standing, want)
	}
	refused := r.beginCausalRoute(t, record.RequesterPerson, causalLanded)
	if !refused.finished || len(refused.remote.keys) != 0 || refused.own != nil || refused.echo != nil || refused.request != nil {
		t.Fatalf("the refused route = %+v, want 409 with no status request, own fact, event or request", refused)
	}
	if after, err := r.client.IssueRow(r.ctx, mnwChild); err != nil || after.LastSeq != reading.LastSeq || after.Status != reading.Status {
		t.Fatalf("the refused route fenced the active outbox writer: %+v, %v; want %+v", after, err, reading)
	}
	if events := loggedEventsAfter(t, r.client, mnwChild, reading.LastSeq); len(events) != 0 {
		t.Fatalf("the refused route left events %+v while the outbox writer was active, want none", events)
	}
	if got := ownWriteRowsIn(t, r.pool, mnwChild); !slices.Equal(got, standing) {
		t.Fatalf("the refused route changed the active outbox reservation from %q to %q", standing, got)
	}
	if got := fenceOrderRequests(t, r); !slices.Equal(got, requestsBefore) {
		t.Fatalf("the refused route changed requests from %q to %q", requestsBefore, got)
	}
	if !r.pool.InFlight().Active(operation) {
		t.Fatalf("the outbox writer's operation %q is not locally in flight", operation)
	}
	active.before.open()
	if err := testwait.Receive(t, "the unfenced outbox turn to finish", outboxDone); err != nil {
		t.Fatal(err)
	}
	outboxDone = nil
	if r.pool.InFlight().Active(operation) {
		t.Fatalf("the finished outbox operation %q is still registered in flight", operation)
	}
	events := loggedEventsAfter(t, r.client, mnwChild, reading.LastSeq)
	facts := issueFactsOf(events)
	if len(events) != 1 || len(facts) != 1 || !facts[0].DaemonActor || facts[0].Status != "todo" || facts[0].Seq != reading.LastSeq+1 {
		t.Fatalf("the released outbox writer's events = %+v, want its one real todo write at the original reading and no fence", events)
	}
}
