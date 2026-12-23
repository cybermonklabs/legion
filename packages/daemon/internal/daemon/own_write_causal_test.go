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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The tests of two status requests a caller makes, one after the other, on a closed child whose
// work merged, through the real set_status and rerun_child routes against a real Dispatch. Each
// schedule makes the two remote writes in their causal order and then applies what each actually
// left, its route's own fact and its Dispatch event, in one legal order. The request the first
// committed write made must survive with its asker whichever representation applies first, and
// a later committed todo on the change it opened asks for the work that change is doing already,
// so it only reasserts the status.

// causalWriteOutcome is what happens to one status request on its way to Dispatch and back, which
// decides what it leaves: only a committed write has a Dispatch event, and only a writer that had
// Dispatch's answer applies its own fact.
type causalWriteOutcome string

const (
	causalLanded        causalWriteOutcome = "landed"
	causalRefused       causalWriteOutcome = "refused"
	causalLostCommitted causalWriteOutcome = "lost-answer-committed"
	causalLostUnsent    causalWriteOutcome = "lost-answer-uncommitted"
	causalRetriedUnsent causalWriteOutcome = "uncommitted-then-same-reading-retry"
)

// causalWriteOutcomes is every outcome, in the order the matrix names them.
var causalWriteOutcomes = []causalWriteOutcome{causalLanded, causalRefused, causalLostCommitted, causalLostUnsent, causalRetriedUnsent}

// causalWriteDispatch is the real Dispatch client, but for the transport of the route's status
// request. Every commit, event, sequence fence and keyed replay is the real scratch Dispatch's: a
// refused request loses its reading to a real message first, an unsent one never reaches
// Dispatch, and a lost answer is the real answer, kept here, that the route never gets.
type causalWriteDispatch struct {
	dispatch.Client
	outcome causalWriteOutcome
	keys    []string
	written dispatch.Issue
	err     error
}

func (d *causalWriteDispatch) SetStatusAtKeyed(ctx context.Context, reading dispatch.Issue, status, key string) (dispatch.Issue, error) {
	d.keys = append(d.keys, key)
	if d.outcome == causalLostUnsent || d.outcome == causalRetriedUnsent && len(d.keys) == 1 {
		return dispatch.Issue{}, errors.New("the connection ended before the status request was sent")
	}
	if d.outcome == causalRefused {
		if err := d.Client.PostMessage(ctx, reading.Key, "A message committed after the status writer's reading.", ""); err != nil {
			return dispatch.Issue{}, err
		}
	}
	d.written, d.err = d.Client.SetStatusAtKeyed(ctx, reading, status, key)
	if d.err == nil && d.outcome == causalLostCommitted {
		return dispatch.Issue{}, errors.New("the status response was lost after Dispatch committed")
	}
	return d.written, d.err
}

// causalRouteStop is either the route held at its own fact's preparation, once its write had
// Dispatch's answer and kept it, or the route's whole HTTP answer. The fact is the one the route
// itself made (intake.OwnStatusWrite), never one the test builds.
type causalRouteStop struct {
	fact   *intake.DispatchIssue
	answer *httptest.ResponseRecorder
}

// causalRouteCall is one route request of a schedule and what it left: its own fact, held until
// the schedule applies it, its write's Dispatch event, and the request it makes where it is new
// work.
type causalRouteCall struct {
	remote       *causalWriteDispatch
	milestones   chan causalRouteStop
	done         chan *httptest.ResponseRecorder
	release      chan struct{}
	releaseOnce  sync.Once
	finished     bool
	own          *intake.DispatchIssue
	echo         *intake.DispatchIssue
	echoApplied  bool
	ownApplied   bool
	request      *workflow.Request
	readingSeq   int64
	closedAtCall bool

	// stopMu is held by the route's own preparation while it runs, and by its schedule's cleanup
	// while that marks the call stopped: once stopped, the route prepares nothing on the rig, which
	// the next schedule resets even where the cleanup gave up waiting for the route.
	stopMu  sync.Mutex
	stopped bool
}

// causalRig is one schedule's daemon: the merged-new-work rig over a store, its child closed with
// its merge known, so a todo on it starts a change at once, and the root's architect, which owns
// the child, supervised so that its grant redeems.
type causalRig struct {
	*mnwRig
	d         *mnwDispatch
	client    *dispatch.HTTPClient
	sup       *supervisor
	grants    *credential.Grants
	owner     claim.Token
	architect supervise.Claim
}

// newCausalRig closes the child in Dispatch where it is not closed, and stands the daemon's record
// of it at that sequence, closed and merged, on the caller's isolated pool.
func newCausalRig(t *testing.T, d *mnwDispatch, client *dispatch.HTTPClient, rootSeq int64, pool *store.Pool) *causalRig {
	t.Helper()
	local := *d
	local.t = t
	shown, err := client.IssueRow(t.Context(), mnwChild)
	if err != nil {
		t.Fatalf("read the child before the schedule: %v", err)
	}
	closedSeq := shown.LastSeq
	if shown.Status != record.DoneStatus {
		closedSeq = local.patch(mnwChild, map[string]any{"status": record.DoneStatus})
	}
	r := newMNWRigOn(t, pool, client, "")
	r.liveTree(rootSeq, closedSeq)
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.PutMergeSnapshot(ctx, tx, mnwChild, record.Merge{Number: 43, Head: strings.Repeat("1", 40),
			SHA: strings.Repeat("2", 40), Base: "main", Repo: liveRepo, MergedAt: r.clock().Add(-time.Hour)})
		return err
	})
	owner, err := claim.NewToken(mnwToken, mnwRoot, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	seedSessionClaim(t, r.pool, string(owner), mnwToken, mnwRoot, mnwRoot, "ses-causal-owner")
	sup, _ := newOutboxSupervisor(t, mnwToken, t.TempDir())
	machine, _, err := createPinnedForTest(t, sup, r.ctx, supervise.Claim{Token: owner, Project: mnwToken, Tree: mnwRoot, Issue: mnwRoot,
		Role: claim.RoleArchitect, State: supervise.StateReady, Session: "ses-causal-owner",
		CapabilityHash: []byte("causal-owner-capability"), PluginContract: api.DaemonAPIVersion()}, "")
	if err != nil {
		t.Fatal(err)
	}
	return &causalRig{mnwRig: r, d: &local, client: client, sup: sup, grants: credential.New(nil), owner: owner, architect: machine.Claim()}
}

// consumerApply applies fact as the Dispatch consumer does: the daemon's preparation of it
// (prepareRepository, which first applies an earlier caller's write the fact would pass over),
// then the fact path with the daemon's handlers.
func (r *causalRig) consumerApply(t *testing.T, fact intake.DispatchIssue) {
	t.Helper()
	prepared, err := r.w.prepareRepository(r.ctx, fact)
	if err != nil {
		t.Fatalf("prepare the event %d of %s as the consumer does: %v", fact.Seq, fact.Key, err)
	}
	r.facts++
	if _, err := intake.ApplyFact(r.ctx, r.pool, "dispatch", fmt.Sprintf("causal-consumer-%d", r.facts), prepared, r.handlers...); err != nil {
		t.Fatalf("apply the event %d of %s as the consumer does: %v", fact.Seq, fact.Key, err)
	}
}

// beginCausalRoute starts the route request role makes, set_status for the operator's grant and a
// controller session's, rerun_child for the owning architect, and returns once its write has
// Dispatch's answer or its route has answered: a route held at its own fact's preparation waits
// for the schedule, which then runs the daemon's own preparation of it (prepareObserved). A write
// sent again after it was never sent is the same request at the same reading, which sends the
// standing row's key again: one operation, never a second request.
func (r *causalRig) beginCausalRoute(t *testing.T, role claim.Role, outcome causalWriteOutcome) *causalRouteCall {
	t.Helper()
	reading, err := r.client.IssueRow(r.ctx, mnwChild)
	if err != nil {
		t.Fatal(err)
	}
	call := &causalRouteCall{remote: &causalWriteDispatch{Client: r.client, outcome: outcome},
		milestones: make(chan causalRouteStop, 2), done: make(chan *httptest.ResponseRecorder, 1), release: make(chan struct{}),
		readingSeq: reading.LastSeq, closedAtCall: r.issue(mnwChild).Phase == phase.Done}
	var grant credential.Grant
	path := "/legion/v1/issues/status"
	fields := map[string]any{"issue": mnwChild, "status": "todo", "expectedSequence": reading.LastSeq}
	switch role {
	case record.RequesterPerson:
		grant, err = r.grants.MintOperatorController(1)
	case claim.RoleController:
		grant, err = r.grants.MintController("ses-causal-controller", 1)
	case claim.RoleArchitect:
		grant, err = r.grants.Mint(r.architect)
		// rerun_child reads the child from Dispatch itself and takes only the grant and the issue.
		path = "/legion/v1/children/rerun"
		fields = map[string]any{"issue": mnwChild}
	default:
		t.Fatalf("no status route for asker %s", role)
	}
	if err != nil {
		t.Fatal(err)
	}
	handler := api.NewServer("127.0.0.1", 0, api.Options{Project: mnwToken, DispatchProject: mnwProject,
		Steps: config.DesignGateRootIssues.Steps(), Supervisor: r.sup, Grants: r.grants, Pool: r.pool, Record: r.records,
		Handlers: r.handlers, Dispatch: call.remote, Log: quietLogger(),
		PrepareRepository: func(ctx context.Context, fact intake.DispatchIssue) (intake.DispatchIssue, error) {
			call.milestones <- causalRouteStop{fact: &fact}
			select {
			case <-call.release:
				call.stopMu.Lock()
				defer call.stopMu.Unlock()
				if call.stopped {
					return fact, errCausalScheduleEnded
				}
				return r.w.prepareObserved(ctx, fact)
			case <-ctx.Done():
				return fact, ctx.Err()
			}
		},
	}).Handler
	fields["grantId"] = grant.ID
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	start := func() {
		go func() {
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, bytes.NewReader(body)))
			call.milestones <- causalRouteStop{answer: answer}
			call.done <- answer
		}()
	}
	// The route's request ends with the schedule (t.Context), and the cleanup marks it stopped before
	// it lets a held route go, so a route still running when the wait below gives up prepares nothing.
	t.Cleanup(func() {
		call.stopMu.Lock()
		call.stopped = true
		call.stopMu.Unlock()
		call.releaseOnce.Do(func() { close(call.release) })
		if !call.finished {
			testwait.Receive(t, "the held status route to finish during cleanup", call.done)
		}
	})
	start()
	stopped := testwait.Receive(t, "the status route's remote outcome or own-fact preparation", call.milestones)
	if outcome == causalRetriedUnsent && len(call.remote.keys) != 0 {
		if stopped.answer == nil || stopped.answer.Code != http.StatusBadGateway {
			t.Fatalf("the unsent attempt = %+v, want 502 before its same-reading retry", stopped)
		}
		testwait.Receive(t, "the unsent attempt to finish", call.done)
		standing := ownWriteRowsIn(t, r.pool, mnwChild)
		start()
		stopped = testwait.Receive(t, "the same-reading retry's outcome or preparation", call.milestones)
		if len(call.remote.keys) != 2 || call.remote.keys[0] != call.remote.keys[1] {
			t.Fatalf("the retry sent keys %q, want the one standing operation's key twice (standing rows %q)", call.remote.keys, standing)
		}
	}
	call.own = stopped.fact
	if stopped.answer != nil {
		testwait.Receive(t, "the answered status route to finish", call.done)
		call.finished = true
		switch {
		case len(call.remote.keys) == 0:
			changed := strings.Contains(stopped.answer.Body.String(), "ISSUE_CHANGED")
			running := role == claim.RoleArchitect && strings.Contains(stopped.answer.Body.String(), "CHILD_RUNNING")
			if stopped.answer.Code != http.StatusConflict || !changed && !running {
				t.Fatalf("a route that sent no status request = %d %s, want an occupied or stale reading, or rerun_child's running child",
					stopped.answer.Code, stopped.answer.Body)
			}
		case outcome == causalRefused:
			var refusal *dispatch.Error
			if !errors.As(call.remote.err, &refusal) || refusal.Code != "ISSUE_CHANGED" || stopped.answer.Code != http.StatusConflict {
				t.Fatalf("the remote refusal = %v, route %d %s, want Dispatch's ISSUE_CHANGED", call.remote.err, stopped.answer.Code, stopped.answer.Body)
			}
		case stopped.answer.Code != http.StatusBadGateway:
			t.Fatalf("the lost-answer route = %d %s, want 502", stopped.answer.Code, stopped.answer.Body)
		}
	}
	events := issueFactsOf(loggedEventsAfter(t, r.client, mnwChild, reading.LastSeq))
	if call.remote.written.LastSeq <= reading.LastSeq {
		if len(events) != 0 || call.own != nil && call.remote.err != nil {
			t.Fatalf("a request Dispatch committed nothing of produced the status events %+v or an own fact %+v", events, call.own)
		}
		return call
	}
	if call.remote.err != nil || len(events) != 1 || events[0].Seq != call.remote.written.LastSeq || !events[0].DaemonActor ||
		events[0].Requester != "" || events[0].Status != "todo" {
		t.Fatalf("the committed status request = %+v, %v, events %+v; want its actual daemon todo at the answered sequence",
			call.remote.written, call.remote.err, events)
	}
	call.echo = &events[0]
	person := ""
	if role == record.RequesterPerson {
		person = operatorPersonOfRoute
	}
	request := workflow.RequestOf(intake.OwnStatusWrite(call.remote.written, role, person))
	call.request = &request
	if outcome == causalLostCommitted {
		if call.own != nil {
			t.Fatal("a lost response produced an own fact")
		}
	} else if call.own == nil || call.own.Delivered == nil || call.own.Delivered.Requester != role {
		t.Fatalf("the route's own fact = %+v, want its actual delivered event for %s", call.own, role)
	}
	return call
}

// errCausalScheduleEnded is a route's preparation once the schedule that started it has ended.
var errCausalScheduleEnded = errors.New("the schedule that started this route has ended, and its rig prepares nothing more")

// operatorPersonOfRoute is the person a write through the operator's grant names (api's
// operatorPerson).
const operatorPersonOfRoute = "operator"

// causalRouteAction is one step of a schedule: the remote write of a request, its route's own
// fact, or its Dispatch event as the consumer delivers it.
type causalRouteAction struct {
	write int
	kind  string
}

func (a causalRouteAction) String() string { return fmt.Sprintf("%s%d", a.kind, a.write+1) }

// causalEnabled is every step the requests' actual outcomes leave legal next: the first write, the
// second only once the first has its outcome, and each committed write's event and each own fact
// its route kept, in any order. A refused or unsent request leaves neither, and a lost answer of a
// committed write only its event. The consumer's delayed nak of an event lets a later event apply
// before it, so the two events apply in either order.
func causalEnabled(calls [2]*causalRouteCall) []causalRouteAction {
	var actions []causalRouteAction
	for i, call := range calls {
		if call == nil {
			if i == 0 || calls[i-1] != nil {
				actions = append(actions, causalRouteAction{write: i, kind: "write"})
			}
			continue
		}
		if call.own != nil && !call.ownApplied {
			actions = append(actions, causalRouteAction{write: i, kind: "own"})
		}
		if call.echo != nil && !call.echoApplied {
			actions = append(actions, causalRouteAction{write: i, kind: "echo"})
		}
	}
	return actions
}

// causalEchoRetry is a handling of an event that fails, after its fact took its rows and before
// its handlers wrote anything, as a delivery the consumer naks does: ApplyFact rolls back its
// processed mark and its taking of the rows with it.
type causalEchoRetry struct{}

func (causalEchoRetry) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, &intake.RetryLater{After: time.Second, Waiting: true, Err: errors.New("the first echo waits before its retry")}
}

// runCausalSchedule runs one schedule on r: prefix's steps, then the first legal step at each
// point, adding to pending each schedule that takes another legal step there instead, so the
// caller's loop over pending explores every legal order once. It answers the requests and the
// steps the schedule took.
func (r *causalRig) runCausalSchedule(t *testing.T, askers [2]claim.Role, outcomes [2]causalWriteOutcome, prefix []causalRouteAction,
	pending *[][]causalRouteAction) ([2]*causalRouteCall, []causalRouteAction) {
	t.Helper()
	var calls [2]*causalRouteCall
	var trace []causalRouteAction
	for {
		enabled := causalEnabled(calls)
		if len(enabled) == 0 {
			return calls, trace
		}
		action := enabled[0]
		if len(trace) < len(prefix) {
			action = prefix[len(trace)]
			if !slices.Contains(enabled, action) {
				t.Fatalf("prefix %v names an action %v that is not legal after %v; legal %v", prefix, action, trace, enabled)
			}
		} else {
			for _, alternate := range enabled[1:] {
				next := slices.Clone(trace)
				*pending = append(*pending, append(next, alternate))
			}
		}
		trace = append(trace, action)
		call := calls[action.write]
		switch action.kind {
		case "write":
			calls[action.write] = r.beginCausalRoute(t, askers[action.write], outcomes[action.write])
		case "own":
			call.releaseOnce.Do(func() { close(call.release) })
			answer := testwait.Receive(t, "the status route's own fact and HTTP answer", call.done)
			call.finished, call.ownApplied = true, true
			if answer.Code != http.StatusOK {
				t.Fatalf("the own fact of %v in %v = %d %s, want 200", action, trace, answer.Code, answer.Body)
			}
		case "echo":
			if earlier := calls[0]; action.write == 1 && earlier.echo != nil && !earlier.echoApplied {
				// The consumer naks a delivery whose handling fails and pulls the next one, so the
				// later event can apply before the earlier one's retry. The failed handling first.
				before := ownWriteRowsIn(t, r.pool, mnwChild)
				_, err := intake.ApplyFact(r.ctx, r.pool, "dispatch", fmt.Sprintf("causal-failed-%d", earlier.echo.Seq), *earlier.echo, causalEchoRetry{})
				if !waitsForAnEarlierWrite(err) {
					t.Fatalf("the first event's failed handling = %v, want Waiting RetryLater", err)
				}
				if after := ownWriteRowsIn(t, r.pool, mnwChild); !slices.Equal(after, before) {
					t.Fatalf("the failed handling changed the pending writes from %q to %q, want them rolled back", before, after)
				}
			}
			r.consumerApply(t, *call.echo)
			call.echoApplied = true
		}
	}
}

// assertCausalRequests holds the record to the request the schedule's writes made, by their causal
// order: the first write Dispatch committed made a request, a person's (the operator's grant,
// naming no Dispatch user), the controller's or an architect's; a later committed todo on the
// change it opened reasserts its status and adds none; a write Dispatch did not commit makes none.
// The request stands exactly once with its asker. The owner's withdrawal with evidence ends a
// request of the controller or of an architect and is refused for a person's, which a session's
// done leaves open and a person's own done ends, both as Dispatch's events.
func (r *causalRig) assertCausalRequests(t *testing.T, calls [2]*causalRouteCall, trace []causalRouteAction) {
	t.Helper()
	var requests []record.Defect
	r.read(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		requests, err = r.records.OpenDefects(ctx, tx, mnwChild)
		return err
	})
	var initiating *workflow.Request
	for _, call := range calls {
		if call != nil && call.request != nil {
			initiating = call.request
			break
		}
	}
	want := 0
	if initiating != nil {
		want = 1
	}
	if len(requests) != want {
		t.Errorf("trace %v: the open requests = %+v, want %d: the first committed write's, %+v", trace, requests, want, initiating)
	}
	for _, request := range requests {
		if initiating == nil || request.Text != initiating.Text || request.Kind != record.DefectKindRequest || request.Role != initiating.Requester ||
			request.Person != initiating.Person {
			t.Errorf("trace %v: request %+v is not the initiating request %+v: its asker was lost or another's taken", trace, request, initiating)
			continue
		}
		result, err := intake.ApplyFact(r.ctx, r.pool, "api", fmt.Sprintf("causal-withdraw-%d", request.ID), intake.DefectWithdrawal{
			Issue: mnwChild, Defect: request.ID, By: r.owner, Reason: "pull request #43 already contains the requested work",
		}, r.handlers...)
		if err != nil {
			t.Fatal(err)
		}
		if initiating.Requester == record.RequesterPerson {
			if result.Refusal == nil || result.Refusal.Code != "DEFECT_REQUEST_OF_A_PERSON" {
				t.Errorf("trace %v: the owner's withdrawal of the person's request %d = %+v, want DEFECT_REQUEST_OF_A_PERSON", trace, request.ID, result)
			}
		} else if result.Refusal != nil || result.Defect == nil || result.Defect.State != intake.DefectWithdrawn {
			t.Errorf("trace %v: the owner's evidenced withdrawal of the %s request %d = %+v, want it withdrawn", trace, initiating.Requester, request.ID, result)
		}
	}
	if initiating == nil || initiating.Requester != record.RequesterPerson || len(requests) != 1 {
		return
	}
	id := requests[0].ID
	patchAndApply := func(identity scratchIdentity, status string) {
		t.Helper()
		before, err := r.client.IssueRow(r.ctx, mnwChild)
		if err != nil {
			t.Fatal(err)
		}
		dispatchCallAs(t, r.d.server.base, http.MethodPatch, "/api/v1/issues/"+mnwChild, map[string]any{"status": status}, nil, identity)
		for _, fact := range issueFactsOf(loggedEventsAfter(t, r.client, mnwChild, before.LastSeq)) {
			r.consumerApply(t, fact)
		}
	}
	defect := func() *record.Defect {
		t.Helper()
		var held *record.Defect
		r.read(func(ctx context.Context, tx pgx.Tx) error {
			var err error
			held, err = r.records.Defect(ctx, tx, mnwChild, id)
			return err
		})
		return held
	}
	patchAndApply(asSession, record.DoneStatus)
	if after := defect(); after == nil || !after.Open() {
		t.Errorf("trace %v: a session's done ended the person's request: %+v", trace, after)
	}
	patchAndApply(asPerson, "icebox")
	patchAndApply(asPerson, record.DoneStatus)
	if after := defect(); after == nil || after.WithdrawReason != record.DefectClosedByPerson {
		t.Errorf("trace %v: the person's own done left the request %+v, want it ended %s", trace, after, record.DefectClosedByPerson)
	}
}

// causalDispatch is a scratch Dispatch that the schedules run on one store share, one at a time:
// project ACME on acme/widgets, its root ACME-1 running under the legion label, and the child
// ACME-2 the schedules write, with the root's sequence.
func causalDispatch(t *testing.T) (*mnwDispatch, *dispatch.HTTPClient, int64) {
	t.Helper()
	d := newMNWDispatch(t)
	dispatchCall(t, d.server.base, http.MethodPut, "/api/v1/projects/"+mnwProject+"/default-repository", map[string]string{"repo": liveRepo}, nil)
	rootSeq := d.patch(mnwRoot, map[string]any{"status": "in_progress", "labels": []string{"legion"}})
	return d, dispatch.New(d.server.base, api.DaemonAPIVersion(), dispatch.BearerTransport(d.server.token, nil)), rootSeq
}

// The operator's write initiates work on the closed child, and the controller's write is fenced
// on its committed reading, both before either route's own fact or the consumer's event applies.
// The controller's todo reasserts the status of the change the operator's opened, so the person's
// request alone must stand, exactly once, whichever of the four representations applies first: 24
// orders. Where the controller's event applies before the operator's, the operator's first handling
// fails first, as a nak does.
func TestAscendingStatusWritesKeepTheEarlierPersonsRequest(t *testing.T) {
	t.Parallel()
	d, client, rootSeq := causalDispatch(t)
	shared := newCausalStore(t)
	askers := [2]claim.Role{record.RequesterPerson, claim.RoleController}
	pending := [][]causalRouteAction{{{write: 0, kind: "write"}, {write: 1, kind: "write"}}}
	cases := 0
	for len(pending) != 0 {
		prefix := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		cases++
		t.Run(fmt.Sprintf("schedule-%d-%v", cases, prefix), func(t *testing.T) {
			shared.reset(t)
			r := newCausalRig(t, d, client, rootSeq, shared.pool)
			calls, trace := r.runCausalSchedule(t, askers, [2]causalWriteOutcome{causalLanded, causalLanded}, prefix, &pending)
			for i, call := range calls {
				if call == nil || call.request == nil || call.own == nil || call.echo == nil || !call.closedAtCall {
					t.Fatalf("trace %v: write %d did not commit from the closed record with its own fact held: %+v", trace, i+1, call)
				}
			}
			if calls[1].readingSeq != calls[0].remote.written.LastSeq {
				t.Fatalf("trace %v: the second write read %d, want the first write's committed sequence %d", trace, calls[1].readingSeq, calls[0].remote.written.LastSeq)
			}
			r.assertCausalRequests(t, calls, trace)
		})
	}
	if cases != 24 {
		t.Fatalf("generated %d representation orders, want all 24 orders of the two own facts and the two events", cases)
	}
}

// causalStore is a store a matrix's schedules run on in turn: the tables a fresh migration leaves
// empty, which each schedule's reset empties again, and every other table's rows, which no
// schedule may change. held is one query that names (by its place in empty) each empty table a
// schedule wrote: one that holds a row now, or whose own sequence (sequences, of the table at the
// same place in owners) a row drew from, though the row may be gone. No schedule writes two empty
// tables one of which names the other by a foreign key, so reset deletes in empty's order; one that
// did would fail its reset on that key, by name.
type causalStore struct {
	pool      *store.Pool
	empty     []string
	seeded    map[string]int64
	held      string
	sequences []string
	owners    []int32
}

func newCausalStore(t *testing.T) *causalStore {
	t.Helper()
	s := &causalStore{pool: isolatedOutboxPool(t), seeded: map[string]int64{}}
	rows, err := s.pool.Query(t.Context(), `select tablename from pg_tables where schemaname = current_schema() order by tablename`)
	if err != nil {
		t.Fatalf("list the store's tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the store's tables: %v", err)
	}
	empty := map[string]bool{}
	for _, table := range tables {
		if count := s.count(t, table); count != 0 {
			s.seeded[table] = count
		} else {
			empty[table] = true
		}
	}
	if len(empty) == 0 {
		t.Fatal("the migration left no table empty, so no schedule's rows can be told from its rows")
	}
	emptyAt := map[string]int32{}
	var held []string
	for _, table := range tables {
		if !empty[table] {
			continue
		}
		emptyAt[table] = int32(len(s.empty))
		held = append(held, fmt.Sprintf("(%d, exists (select from %s))", len(s.empty), pgx.Identifier{table}.Sanitize()))
		s.empty = append(s.empty, pgx.Identifier{table}.Sanitize())
	}
	// A table's own sequence is a serial column's (an auto dependency) or an identity column's (an
	// internal one): the sequences truncate's restart identity restarts.
	rows, err = s.pool.Query(t.Context(), `select seq.relname, tbl.relname from pg_class seq
		join pg_depend d on d.classid = 'pg_class'::regclass and d.objid = seq.oid and d.refclassid = 'pg_class'::regclass and d.deptype in ('a', 'i')
		join pg_class tbl on tbl.oid = d.refobjid
		where seq.relkind = 'S' and seq.relnamespace = current_schema()::text::regnamespace`)
	if err != nil {
		t.Fatalf("list the store's sequences: %v", err)
	}
	owned, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Sequence, Owner string }])
	if err != nil {
		t.Fatalf("list the store's sequences: %v", err)
	}
	for _, sequence := range owned {
		if at, ok := emptyAt[sequence.Owner]; ok {
			s.sequences, s.owners = append(s.sequences, sequence.Sequence), append(s.owners, at)
		}
	}
	// A sequence's last value is null until a row draws from it, and again once reset restarts it.
	s.held = `select n from (values ` + strings.Join(held, ", ") + `) as held(n, wrote) where wrote
		union select own.n from unnest($1::text[], $2::int[]) as own(seq, n)
		join pg_sequences s on s.schemaname = current_schema() and s.sequencename = own.seq where s.last_value is not null`
	return s
}

func (s *causalStore) count(t *testing.T, table string) int64 {
	t.Helper()
	var count int64
	if err := s.pool.QueryRow(t.Context(), `select count(*) from `+pgx.Identifier{table}.Sanitize()).Scan(&count); err != nil {
		t.Fatalf("count the rows of %s: %v", table, err)
	}
	return count
}

// reset empties every table the migration left empty, with its sequences, once the schedule before
// has ended and its cleanups have run, and fails where a schedule changed a table the migration
// filled. Only the empty tables the schedule wrote (held) hold a row or a drawn sequence: reset
// deletes their rows, in empty's order and in one transaction, and restarts each drawn sequence at
// its start. The restart is what lets held see only the tables the next schedule writes (a drawn
// sequence marks its table as written until it restarts), and gives each schedule's rows the ids a
// fresh store gives them; no assertion reads an id. Every other empty table holds no row and its
// sequence stands where the migration left it. It truncates nothing: a truncate gives each table,
// its indexes and every table whose foreign key names it new files, which every connection of the
// pool then reads again, and that cost each schedule more than its own steps.
func (s *causalStore) reset(t *testing.T) {
	t.Helper()
	rows, err := s.pool.Query(t.Context(), s.held, s.sequences, s.owners)
	if err != nil {
		t.Fatalf("find the tables the schedule before wrote: %v", err)
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatalf("find the tables the schedule before wrote: %v", err)
	}
	if len(written) != 0 {
		slices.Sort(written)
		var deletes strings.Builder
		for _, at := range written {
			deletes.WriteString("delete from " + s.empty[at] + ";\n")
		}
		// With no arguments, Exec sends the deletes as one simple query, which runs in one transaction.
		if _, err := s.pool.Exec(t.Context(), deletes.String()); err != nil {
			t.Fatalf("empty the store's tables between schedules: %v", err)
		}
		if _, err := s.pool.Exec(t.Context(), `select setval(format('%I.%I', schemaname, sequencename)::regclass, start_value, false)
			from pg_sequences where schemaname = current_schema() and sequencename = any($1) and last_value is not null`, s.sequences); err != nil {
			t.Fatalf("restart the store's sequences between schedules: %v", err)
		}
	}
	for table, want := range s.seeded {
		if got := s.count(t, table); got != want {
			t.Fatalf("the table %s, which the migration filled with %d rows, holds %d: a schedule changed it", table, want, got)
		}
	}
}

type causalOutcomeBlock int

const (
	causalAllOutcomes causalOutcomeBlock = iota
	causalLandedSecond
	causalRetriedSecond
	causalOtherOutcomes
)

// The four rows in which both planned writes can leave an own fact have the most schedules.
// Split them by the second outcome. An architect going second has fewer schedules because
// rerun_child can refuse a running child, so those pairs each keep all their rows together.
func causalBlockOf(first, second causalWriteOutcome) causalOutcomeBlock {
	if first == causalLanded || first == causalRetriedUnsent {
		switch second {
		case causalLanded:
			return causalLandedSecond
		case causalRetriedUnsent:
			return causalRetriedSecond
		}
	}
	return causalOtherOutcomes
}

// runCausalRequestBlock exercises every legal order the two real routes leave for each selected
// outcome row. The block owns one scratch Dispatch and one daemon store, which it resets between
// schedules. No two blocks share the child or the daemon record they write.
func runCausalRequestBlock(t *testing.T, first, second claim.Role, block causalOutcomeBlock) {
	t.Helper()
	askers := [2]claim.Role{first, second}
	d, client, rootSeq := causalDispatch(t)
	shared := newCausalStore(t)
	rows, schedules := 0, 0
	for _, firstOutcome := range causalWriteOutcomes {
		for _, secondOutcome := range causalWriteOutcomes {
			if block != causalAllOutcomes && block != causalBlockOf(firstOutcome, secondOutcome) {
				continue
			}
			rows++
			outcomes := [2]causalWriteOutcome{firstOutcome, secondOutcome}
			t.Run(fmt.Sprintf("%s-%s", outcomes[0], outcomes[1]), func(t *testing.T) {
				pending := [][]causalRouteAction{nil}
				explored := 0
				for len(pending) != 0 {
					prefix := pending[len(pending)-1]
					pending = pending[:len(pending)-1]
					explored++
					schedules++
					t.Run(fmt.Sprintf("schedule-%d", explored), func(t *testing.T) {
						shared.reset(t)
						r := newCausalRig(t, d, client, rootSeq, shared.pool)
						calls, trace := r.runCausalSchedule(t, askers, outcomes, prefix, &pending)
						t.Logf("trace %v", trace)
						r.assertCausalRequests(t, calls, trace)
					})
				}
			})
		}
	}
	wantRows := 2
	switch block {
	case causalAllOutcomes:
		wantRows = 25
	case causalOtherOutcomes:
		wantRows = 21
	}
	if rows != wantRows {
		t.Fatalf("the outcome block has %d rows, want %d", rows, wantRows)
	}
	t.Logf("explored %d schedules over %d asker and outcome rows", schedules, rows)
}

func TestCausalRequestPersonPersonLanded(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, record.RequesterPerson, record.RequesterPerson, causalLandedSecond)
}

func TestCausalRequestPersonPersonRetried(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, record.RequesterPerson, record.RequesterPerson, causalRetriedSecond)
}

func TestCausalRequestPersonPersonOther(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, record.RequesterPerson, record.RequesterPerson, causalOtherOutcomes)
}

func TestCausalRequestPersonControllerLanded(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, record.RequesterPerson, claim.RoleController, causalLandedSecond)
}

func TestCausalRequestPersonControllerRetried(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, record.RequesterPerson, claim.RoleController, causalRetriedSecond)
}

func TestCausalRequestPersonControllerOther(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, record.RequesterPerson, claim.RoleController, causalOtherOutcomes)
}

func TestCausalRequestPersonArchitect(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, record.RequesterPerson, claim.RoleArchitect, causalAllOutcomes)
}

func TestCausalRequestControllerPersonLanded(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, claim.RoleController, record.RequesterPerson, causalLandedSecond)
}

func TestCausalRequestControllerPersonRetried(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, claim.RoleController, record.RequesterPerson, causalRetriedSecond)
}

func TestCausalRequestControllerPersonOther(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, claim.RoleController, record.RequesterPerson, causalOtherOutcomes)
}

func TestCausalRequestControllerControllerLanded(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, claim.RoleController, claim.RoleController, causalLandedSecond)
}

func TestCausalRequestControllerControllerRetried(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, claim.RoleController, claim.RoleController, causalRetriedSecond)
}

func TestCausalRequestControllerControllerOther(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, claim.RoleController, claim.RoleController, causalOtherOutcomes)
}

func TestCausalRequestControllerArchitect(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, claim.RoleController, claim.RoleArchitect, causalAllOutcomes)
}

func TestCausalRequestArchitectPersonLanded(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, claim.RoleArchitect, record.RequesterPerson, causalLandedSecond)
}

func TestCausalRequestArchitectPersonRetried(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, claim.RoleArchitect, record.RequesterPerson, causalRetriedSecond)
}

func TestCausalRequestArchitectPersonOther(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, claim.RoleArchitect, record.RequesterPerson, causalOtherOutcomes)
}

func TestCausalRequestArchitectControllerLanded(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, claim.RoleArchitect, claim.RoleController, causalLandedSecond)
}

func TestCausalRequestArchitectControllerRetried(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, claim.RoleArchitect, claim.RoleController, causalRetriedSecond)
}

func TestCausalRequestArchitectControllerOther(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, claim.RoleArchitect, claim.RoleController, causalOtherOutcomes)
}

func TestCausalRequestArchitectArchitect(t *testing.T) {
	t.Parallel()
	runCausalRequestBlock(t, claim.RoleArchitect, claim.RoleArchitect, causalAllOutcomes)
}
