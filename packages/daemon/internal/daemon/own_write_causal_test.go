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

type causalWriteOutcome string

const (
	causalLanded        causalWriteOutcome = "landed"
	causalRefused       causalWriteOutcome = "refused"
	causalLostCommitted causalWriteOutcome = "lost-answer-committed"
	causalLostUnsent    causalWriteOutcome = "lost-answer-uncommitted"
	causalRetriedUnsent causalWriteOutcome = "uncommitted-then-same-reading-retry"
)

var causalWriteOutcomes = []causalWriteOutcome{causalLanded, causalRefused, causalLostCommitted, causalLostUnsent, causalRetriedUnsent}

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
		if err := d.Client.PostComment(ctx, reading.Key, "A message committed after the status writer's reading.", ""); err != nil {
			return dispatch.Issue{}, err
		}
	}
	d.written, d.err = d.Client.SetStatusAtKeyed(ctx, reading, status, key)
	if d.err == nil && d.outcome == causalLostCommitted {
		return dispatch.Issue{}, errors.New("the status response was lost after Dispatch committed")
	}
	return d.written, d.err
}

type causalRouteStop struct {
	fact   *intake.DispatchIssue
	answer *httptest.ResponseRecorder
}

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

	stopMu  sync.Mutex
	stopped bool
}

type causalRig struct {
	*mnwRig
	d         *mnwDispatch
	client    *dispatch.HTTPClient
	sup       *supervisor
	grants    *credential.Grants
	owner     claim.Token
	architect supervise.Claim
	store     *causalStore
	rootSeq   int64
}

func newCausalFixture(t *testing.T) *causalRig {
	t.Helper()
	d, client, rootSeq := causalDispatch(t)
	shared := newCausalStore(t)
	r := newCausalRigOn(t, d, client, rootSeq, shared.pool)
	r.store = shared
	return r
}

func newCausalRig(t *testing.T, d *mnwDispatch, client *dispatch.HTTPClient, rootSeq int64, pool *store.Pool) *causalRig {
	t.Helper()
	r := newCausalRigOn(t, d, client, rootSeq, pool)
	r.seed(t)
	return r
}

func newCausalRigOn(t *testing.T, d *mnwDispatch, client *dispatch.HTTPClient, rootSeq int64, pool *store.Pool) *causalRig {
	t.Helper()
	local := *d
	local.t = t
	r := newMNWRigOn(t, pool, client, "")
	owner, err := claim.NewToken(mnwToken, mnwRoot, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	sup, _ := newOutboxSupervisor(t, mnwToken, t.TempDir())
	machine, _, err := createPinnedForTest(t, sup, r.ctx, supervise.Claim{Token: owner, Project: mnwToken, Tree: mnwRoot, Issue: mnwRoot,
		Role: claim.RoleArchitect, State: supervise.StateReady, Session: "ses-causal-owner",
		CapabilityHash: []byte("causal-owner-capability"), PluginContract: api.DaemonAPIVersion()})
	if err != nil {
		t.Fatal(err)
	}
	return &causalRig{mnwRig: r, d: &local, client: client, sup: sup, owner: owner, architect: machine.Claim(), rootSeq: rootSeq}
}

func (r *causalRig) reset(t *testing.T) {
	t.Helper()
	r.store.reset(t)
	r.facts = 0
	r.seen.mu.Lock()
	clear(r.seen.recorded)
	r.seen.recorded = r.seen.recorded[:0]
	r.seen.mu.Unlock()
	r.seed(t)
}

func (r *causalRig) seed(t *testing.T) {
	t.Helper()
	r.mnwRig.t = t
	r.d.t = t
	r.grants = credential.New(nil)
	shown, err := r.client.IssueRow(t.Context(), mnwChild)
	if err != nil {
		t.Fatalf("read the child before the schedule: %v", err)
	}
	closedSeq := shown.LastSeq
	if shown.Status != record.DoneStatus {
		closedSeq = r.d.patch(mnwChild, map[string]any{"status": record.DoneStatus})
	}
	r.liveTree(r.rootSeq, closedSeq)
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.PutMergeSnapshot(ctx, tx, mnwChild, record.Merge{Number: 43, Head: strings.Repeat("1", 40),
			SHA: strings.Repeat("2", 40), Base: "main", Repo: liveRepo, MergedAt: r.clock().Add(-time.Hour)})
		return err
	})
	seedSessionClaim(t, r.pool, string(r.owner), mnwToken, mnwRoot, mnwRoot, "ses-causal-owner")
}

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

var errCausalScheduleEnded = errors.New("the schedule that started this route has ended, and its rig prepares nothing more")

const operatorPersonOfRoute = "operator"

type causalRouteAction struct {
	write int
	kind  string
}

func (a causalRouteAction) String() string { return fmt.Sprintf("%s%d", a.kind, a.write+1) }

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

type causalEchoRetry struct{}

func (causalEchoRetry) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, &intake.RetryLater{After: time.Second, Waiting: true, Err: errors.New("the first echo waits before its retry")}
}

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
	before, err := r.client.IssueRow(r.ctx, mnwChild)
	if err != nil {
		t.Fatal(err)
	}
	seq := before.LastSeq
	patchAndApply := func(identity scratchIdentity, status string) {
		t.Helper()
		var edited createdIssue
		dispatchCallAs(t, r.d.server.base, http.MethodPatch, "/api/v1/issues/"+mnwChild, map[string]any{"status": status}, &edited, identity)
		for _, fact := range issueFactsOf(loggedEventsAfter(t, r.client, mnwChild, seq)) {
			r.consumerApply(t, fact)
		}
		seq = edited.LastSeq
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

func causalDispatch(t *testing.T) (*mnwDispatch, *dispatch.HTTPClient, int64) {
	t.Helper()
	d := newMNWDispatch(t)
	dispatchCall(t, d.server.base, http.MethodPut, "/api/v1/projects/"+mnwProject+"/default-repository", map[string]string{"repo": liveRepo}, nil)
	rootSeq := d.patch(mnwRoot, map[string]any{"status": "in_progress", "labels": []string{"legion"}})
	return d, dispatch.New(d.server.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, mnwProject, nil)), rootSeq
}

func TestAscendingStatusWritesKeepTheEarlierPersonsRequest(t *testing.T) {
	t.Parallel()
	r := newCausalFixture(t)
	askers := [2]claim.Role{record.RequesterPerson, claim.RoleController}
	pending := [][]causalRouteAction{{{write: 0, kind: "write"}, {write: 1, kind: "write"}}}
	cases := 0
	for len(pending) != 0 {
		prefix := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		cases++
		t.Run(fmt.Sprintf("schedule-%d-%v", cases, prefix), func(t *testing.T) {
			r.reset(t)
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

type causalStore struct {
	pool        *store.Pool
	empty       []string
	seeded      []string
	seededRows  []int64
	seededCount string
	held        string
	sequences   []string
	owners      []int32
}

func newCausalStore(t *testing.T) *causalStore {
	t.Helper()
	s := &causalStore{pool: isolatedOutboxPool(t)}
	rows, err := s.pool.Query(t.Context(), `select tablename from pg_tables where schemaname = current_schema() order by tablename`)
	if err != nil {
		t.Fatalf("list the store's tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the store's tables: %v", err)
	}
	counts := make([]string, len(tables))
	for i, table := range tables {
		counts[i] = `(select count(*) from ` + pgx.Identifier{table}.Sanitize() + `)`
	}
	var sizes []int64
	if err := s.pool.QueryRow(t.Context(), `select array[`+strings.Join(counts, ",")+`]`).Scan(&sizes); err != nil {
		t.Fatalf("count the rows the migration left: %v", err)
	}
	empty := map[string]bool{}
	var seededCounts []string
	for i, table := range tables {
		if count := sizes[i]; count != 0 {
			s.seeded, s.seededRows = append(s.seeded, table), append(s.seededRows, count)
			seededCounts = append(seededCounts, counts[i])
		} else {
			empty[table] = true
		}
	}
	if len(seededCounts) != 0 {
		s.seededCount = `select array[` + strings.Join(seededCounts, ",") + `]`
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
	s.held = `select n from (values ` + strings.Join(held, ", ") + `) as held(n, wrote) where wrote
		union select own.n from unnest($1::text[], $2::int[]) as own(seq, n)
		join pg_sequences s on s.schemaname = current_schema() and s.sequencename = own.seq where s.last_value is not null`
	return s
}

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
		if _, err := s.pool.Exec(t.Context(), deletes.String()); err != nil {
			t.Fatalf("empty the store's tables between schedules: %v", err)
		}
		if _, err := s.pool.Exec(t.Context(), `select setval(format('%I.%I', schemaname, sequencename)::regclass, start_value, false)
			from pg_sequences where schemaname = current_schema() and sequencename = any($1) and last_value is not null`, s.sequences); err != nil {
			t.Fatalf("restart the store's sequences between schedules: %v", err)
		}
	}
	if s.seededCount == "" {
		return
	}
	var counts []int64
	if err := s.pool.QueryRow(t.Context(), s.seededCount).Scan(&counts); err != nil {
		t.Fatalf("count the rows of the tables the migration filled: %v", err)
	}
	for i, table := range s.seeded {
		if counts[i] != s.seededRows[i] {
			t.Fatalf("the table %s, which the migration filled with %d rows, holds %d: a schedule changed it", table, s.seededRows[i], counts[i])
		}
	}
}

func TestEveryOrderOfStatusRequestsFromAPersonThenAPersonKeepsTheInitiatingRequestWhenBothWritesLand(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func exploreStatusOrders(t *testing.T) {
	t.Helper()
	started := time.Now()
	part, ok := statusOrderParts[t.Name()]
	if !ok {
		t.Fatalf("statusOrderParts holds no part for %s", t.Name())
	}
	askers := part.askers
	rows := part.matrix()
	if len(rows) != part.rows {
		t.Fatalf("the matrix holds %d rows, want this part's share of every pair of the 5 outcomes: %d", len(rows), part.rows)
	}
	var schedules, resets, routes, checks atomic.Int64
	count := 2
	if askers[1] == claim.RoleArchitect {
		count = 4
	}
	fixtures := newCausalFixtures(t, count)
	var cases sync.WaitGroup
	for _, outcomes := range rows {
		cases.Go(func() {
			t.Run(fmt.Sprintf("%s-%s", outcomes[0], outcomes[1]), func(t *testing.T) {
				walk := walkCausalSchedules(count, func(n int, prefix []causalRouteAction) (found [][]causalRouteAction) {
					schedules.Add(1)
					r := <-fixtures
					defer func() { fixtures <- r }()
					t.Run(fmt.Sprintf("schedule-%d", n), func(t *testing.T) {
						start := time.Now()
						r.reset(t)
						afterReset := time.Now()
						resets.Add(int64(afterReset.Sub(start)))
						calls, trace := r.runCausalSchedule(t, askers, outcomes, prefix, &found)
						afterRoutes := time.Now()
						routes.Add(int64(afterRoutes.Sub(afterReset)))
						t.Logf("trace %v", trace)
						r.assertCausalRequests(t, calls, trace)
						checks.Add(int64(time.Since(afterRoutes)))
					})
					return found
				})
				for _, problem := range walk.unlikeSerial() {
					t.Error(problem)
				}
			})
		})
	}
	cases.Wait()
	t.Logf("explored %d schedules over %d outcome rows in %s", schedules.Load(), len(rows), time.Since(started))
	t.Logf("time across fixtures: reset and seed %s; status routes and event application %s; assertions and withdrawals %s",
		time.Duration(resets.Load()), time.Duration(routes.Load()), time.Duration(checks.Load()))
}

func newCausalFixtures(t *testing.T, count int) chan *causalRig {
	t.Helper()
	fixtures := make(chan *causalRig, count)
	var built sync.WaitGroup
	var failed atomic.Bool
	for range count {
		built.Go(func() {
			made := false
			defer func() {
				if !made {
					failed.Store(true)
				}
			}()
			fixtures <- newCausalFixture(t)
			made = true
		})
	}
	built.Wait()
	if failed.Load() {
		t.FailNow()
	}
	return fixtures
}

type causalWalk struct {
	mu      sync.Mutex
	changed *sync.Cond
	pending [][]causalRouteAction
	running int
	taken   int
	runs    map[string]int
	found   map[string][][]causalRouteAction
}

func walkCausalSchedules(workers int, run func(n int, prefix []causalRouteAction) [][]causalRouteAction) *causalWalk {
	w := &causalWalk{pending: [][]causalRouteAction{nil}, runs: map[string]int{}, found: map[string][][]causalRouteAction{}}
	w.changed = sync.NewCond(&w.mu)
	var walkers sync.WaitGroup
	for range workers {
		walkers.Go(func() {
			for {
				n, prefix, ok := w.take()
				if !ok {
					return
				}
				w.give(prefix, run(n, prefix))
			}
		})
	}
	walkers.Wait()
	return w
}

func (w *causalWalk) take() (int, []causalRouteAction, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for len(w.pending) == 0 && w.running != 0 {
		w.changed.Wait()
	}
	if len(w.pending) == 0 {
		return 0, nil, false
	}
	prefix := w.pending[len(w.pending)-1]
	w.pending = w.pending[:len(w.pending)-1]
	w.running++
	w.taken++
	return w.taken, prefix, true
}

func (w *causalWalk) give(prefix []causalRouteAction, found [][]causalRouteAction) {
	w.mu.Lock()
	defer w.mu.Unlock()
	key := fmt.Sprint(prefix)
	w.runs[key]++
	w.found[key] = found
	w.pending = append(w.pending, found...)
	w.running--
	w.changed.Broadcast()
}

func (w *causalWalk) unlikeSerial() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	serial := map[string]int{}
	total, atLeast := 0, ""
	pending := [][]causalRouteAction{nil}
	for len(pending) != 0 {
		prefix := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		key := fmt.Sprint(prefix)
		serial[key]++
		total++
		found, ran := w.found[key]
		if !ran {
			atLeast = "at least "
		}
		pending = append(pending, found...)
	}
	keys := slices.Collect(maps.Keys(serial))
	for key := range w.runs {
		if _, held := serial[key]; !held {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var problems []string
	for _, key := range keys {
		if serial[key] != w.runs[key] {
			problems = append(problems, fmt.Sprintf("the serial walk runs the schedule of the prefix %s %d times, the parallel walk %d",
				key, serial[key], w.runs[key]))
		}
	}
	if total != w.taken {
		problems = append(problems, fmt.Sprintf("the serial walk runs %s%d schedules, the parallel walk %d", atLeast, total, w.taken))
	}
	return problems
}
