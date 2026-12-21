//go:build e2e

package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// identifierLiveSubscriptions is every delivery view the harness subscribed one Dispatch process
// to, with the first snapshot of each, and the subscriptions whose snapshot has not arrived yet.
// The hub holds a view only from a Subscribe that names its key until the view's last sub leaves
// (api/delivery_live_hub.go Subscribe and leaveLocked), and the harness is the only client of the
// processes it starts, so a key no earlier subscription of the process named has no view there.
type identifierLiveSubscriptions struct {
	mu      sync.Mutex
	named   map[string]bool
	first   map[string]*identifierLiveFrame
	pending map[identifierLivePendingKey]*identifierLivePending
}

type identifierLivePendingKey struct {
	conn *gws.Conn
	sub  string
}

// identifierLivePending is a subscribe frame the harness wrote: the view, the harness reading just
// before the write, and, for a view an earlier subscription of the process named, that view's
// first snapshot.
type identifierLivePending struct {
	view     identifierLiveView
	before   identifierClockReading
	fresh    bool
	original *identifierLiveFrame
}

var identifierLiveProcesses sync.Map

func identifierLiveSubscriptionsOf(process *dispatchProcess) *identifierLiveSubscriptions {
	subs, _ := identifierLiveProcesses.LoadOrStore(process, &identifierLiveSubscriptions{
		named: map[string]bool{}, first: map[string]*identifierLiveFrame{}, pending: map[identifierLivePendingKey]*identifierLivePending{},
	})
	return subs.(*identifierLiveSubscriptions)
}

// identifierLiveSubscribe writes a subscribe frame for view on conn, a live socket to s's process,
// and records how the hub will answer it. A view no earlier subscription of the process named is
// created by this Subscribe and marked dirty for it (Subscribe's default branch), so the recompute
// that answers it reads its hub sample after the frame is written: its snapshot is fresh. A view an
// earlier subscription named can be answered from the clean body that one's computation left
// (Subscribe's first branch), or by a recompute that may have begun before the frame.
func identifierLiveSubscribe(t *testing.T, s *identifierRoleStack, conn *gws.Conn, sub string, view map[string]any) {
	t.Helper()
	resolved, err := identifierLiveViewOf(view)
	if err != nil {
		t.Fatalf("%s resolve the live view of sub %s: %v", s.Role, sub, err)
	}
	subs := identifierLiveSubscriptionsOf(s.Process)
	subs.mu.Lock()
	pending := &identifierLivePending{view: resolved, fresh: !subs.named[resolved.Key], original: subs.first[resolved.Key]}
	subs.named[resolved.Key] = true
	subs.pending[identifierLivePendingKey{conn, sub}] = pending
	pending.before = identifierReadHarnessClock()
	subs.mu.Unlock()
	if err := conn.WriteJSON(map[string]any{"type": "subscribe", "sub": sub, "view": view}); err != nil {
		t.Fatalf("%s subscribe the live socket (sub %s): %v", s.Role, sub, err)
	}
}

// identifierLiveSnapshotOf is the snapshot raw, just read on conn for sub, as a captured frame: a
// fresh one witnessed by the harness bracket from before its subscribe frame to now, a retained
// one, which holds the exact mapped bytes of its view's first snapshot, bound to that snapshot's
// witness, and any other answer of a view an earlier subscription named a gap.
func identifierLiveSnapshotOf(t *testing.T, s *identifierRoleStack, conn *gws.Conn, sub string, raw []byte) *identifierLiveFrame {
	t.Helper()
	after := identifierReadHarnessClock()
	subs := identifierLiveSubscriptionsOf(s.Process)
	subs.mu.Lock()
	pending := subs.pending[identifierLivePendingKey{conn, sub}]
	delete(subs.pending, identifierLivePendingKey{conn, sub})
	subs.mu.Unlock()
	if pending == nil {
		t.Fatalf("%s read a snapshot of sub %s, which the harness did not subscribe", s.Role, sub)
	}
	frame := &identifierLiveFrame{View: pending.view, Raw: bytes.Clone(raw), Original: pending.original, Origin: identifierLiveRecomputed}
	switch {
	case pending.fresh:
		frame.Origin, frame.Original = identifierLiveFresh, nil
		frame.Witness = &identifierClockWitness{Clock: identifierClockProcess, DispatchPID: s.Process.Cmd.Process.Pid, Before: pending.before, After: after,
			Alignment: s.ClockAlignment, Provenance: "harness time.Now bracket of subscribe " + sub + " to " + pending.view.Key +
				", whose view the subscribe created and marked dirty (api/delivery_live_hub.go Subscribe)"}
		subs.mu.Lock()
		if subs.first[pending.view.Key] == nil {
			subs.first[pending.view.Key] = frame
		}
		subs.mu.Unlock()
	case pending.original != nil:
		mapped, err := identifierLiveMappedClocks(frame.View, frame.Raw, false)
		if err == nil && identifierLiveRetainedError(frame, pending.original, mapped) == nil {
			frame.Origin = identifierLiveRetained
		}
	}
	if err := identifierLivePresetError(frame.View, frame.Raw); err != nil {
		t.Errorf("%s live snapshot of %s fails its preset's derivations: %v", s.Role, frame.View.Key, err)
	}
	t.Logf("live snapshot role=%s pid=%d sub=%s view=%s origin=%s", s.Role, s.Process.Cmd.Process.Pid, sub, frame.View.Key, frame.Origin)
	return frame
}

// identifierRequireLiveRevisions checks each revision of frame whose input holds a mapped clock
// value against the frame's own bytes, for a capture whose comparison keeps the body alone.
func identifierRequireLiveRevisions(t *testing.T, label string, frame *identifierLiveFrame) {
	t.Helper()
	for _, field := range slices.Sorted(maps.Keys(identifierLiveRevisedFields[frame.View.Kind])) {
		if err := identifierLiveRevisionError(frame.Raw, frame.View.Kind, field); err != nil {
			t.Errorf("%s: %v", label, err)
		}
	}
}

// identifierRequireWitnessed checks each mapped clock value of a read whose answer no comparison
// holds against its own witness.
func identifierRequireWitnessed(t *testing.T, label string, body []byte, clocks map[string]identifierClockValue) {
	t.Helper()
	if err := identifierWitnessedValuesError(body, clocks); err != nil {
		t.Errorf("%s: %v", label, err)
	}
}

// identifierPassRecord is what the harness knows of the one reconcile pass a delivery process it
// launched runs: the harness reading just before the launch, the progress each windowed step had
// stored then, which nothing writes until the process starts, so it is what the pass reads, the
// github_rate_limits rows then, and the process. The process's stand-in receipts and its log, both
// whole once it has exited, give the rest, with the rows the pass left each runs backfill it walks
// and the rate limits it left (pass). A record of a window (closeWindow) is instead the one pass a
// running process ran inside that window, its readings taken as the window opened, while the stack
// still held the reconcile's lease, so no pass of the process wrote between them and the pass.
type identifierPassRecord struct {
	role         string
	started      identifierClockReading
	steps        []identifierReconcileStep
	limitsBefore map[string]time.Time
	process      *dispatchProcess
	alignment    *identifierProcessAlignment
	gh           identifierPassStandIn
	pool         *pgxpool.Pool
	// until, set for a record of a window, is the harness reading as that window closed: the
	// record's pass is the one whose lines reached the harness from started until then, and a pass
	// the process ran before, as a stack's own loop does before the stack holds its lease, or after,
	// is none of the record's.
	until *identifierClockReading
	// settled is the witness settle read while pool was open, for a stack that closes its pool
	// before the comparison runs.
	settled *identifierReconcilePass
	// logged makes the record's witness and requests logged once, however many comparisons hold
	// the record.
	logged sync.Once
}

// closeWindow makes the record one of the window it started in, which closes now (until).
func (r *identifierPassRecord) closeWindow() {
	end := identifierReadHarnessClock()
	r.until = &end
}

// settle reads the record's witness now, once its process has exited, so a later pass() answers
// it after the stack's pool has closed.
func (r *identifierPassRecord) settle() {
	r.settled = r.pass()
}

// identifierPassStandIn is a GitHub stand-in that marks each launch of a process that reads it and
// answers the requests it received from one launch until the next.
type identifierPassStandIn interface {
	mark(at identifierClockReading)
	passRequests(started identifierClockReading) []identifierStandInRequest
}

// identifierStandInLaunches attributes a GitHub stand-in's requests to the processes that read it,
// which run one after another: each request's step key (identifierPassStepKey) and receipt, read on
// the harness clock as its handler began, and the harness reading just before each launch.
type identifierStandInLaunches struct {
	launchMu sync.Mutex
	requests []identifierStandInRequest
	marks    []identifierClockReading
}

func (l *identifierStandInLaunches) receive(key string, receipt identifierClockReading) {
	l.launchMu.Lock()
	defer l.launchMu.Unlock()
	l.requests = append(l.requests, identifierStandInRequest{Key: key, Receipt: receipt})
}

// mark records the harness reading just before a process that reads the stand-in is launched.
func (l *identifierStandInLaunches) mark(at identifierClockReading) {
	l.launchMu.Lock()
	defer l.launchMu.Unlock()
	l.marks = append(l.marks, at)
}

// launchedAt reports whether receipt lies from the launch marked at started until the next launch
// marked, which is when the process launched at started ran.
func (l *identifierStandInLaunches) launchedAt(started, receipt identifierClockReading) bool {
	l.launchMu.Lock()
	defer l.launchMu.Unlock()
	if receipt.Mono < started.Mono {
		return false
	}
	for _, mark := range l.marks {
		if mark.Mono > started.Mono && receipt.Mono >= mark.Mono {
			return false
		}
	}
	return true
}

// passRequests is every request the stand-in received from the launch marked at started until the
// next launch it marked: the requests of the process launched at started.
func (l *identifierStandInLaunches) passRequests(started identifierClockReading) []identifierStandInRequest {
	l.launchMu.Lock()
	requests := slices.Clone(l.requests)
	l.launchMu.Unlock()
	var out []identifierStandInRequest
	for _, request := range requests {
		if l.launchedAt(started, request.Receipt) {
			out = append(out, request)
		}
	}
	return out
}

// identifierPassStepKey names a request that a delivery reconcile pass's own steps send after the
// clock sample (*Reconcile).runOnce takes (delivery/reconcile.go:236 at W, :239 at B and H), and
// that nothing else sends: the merged search's GraphQL query, whose merged qualifier holds a window
// from that sample (delivery/github_prs.go mergedPullRequestQuery, reached only from
// reconcileMergedPullRequests), and a workflow runs listing with a created window and no event,
// from reconcileWorkflow and backfillWindow (W's fetchWorkflowRunsPage; B's ListWorkflowRuns and
// H's listWorkflowRuns, each through githubapp's Client.ListWorkflowRuns), named by a digest of its
// workflow path. Any other request names none, since another consumer can send it before the
// sample: the App group's start read sends GET /app/installations, and the permission check's
// installation lookup is a read other callers make too.
func identifierPassStepKey(r *http.Request, body []byte) string {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/graphql" && bytes.Contains(body, []byte("is:pr is:merged merged:")):
		return "search"
	case r.Method == http.MethodGet && !r.URL.Query().Has("event"):
		if windows, err := identifierTargetWindows(r.URL.RequestURI()); err == nil && len(windows) == 1 {
			return identifierRunsStepKey(windows[0].WorkflowPath)
		}
	}
	return ""
}

// identifierReconcilePassStart reads, while no process serves s's database, or, for a record of a
// window (closeWindow), while s holds the reconcile's lease inside that window, each windowed
// step's stored progress (delivery/reconcile.go stepSince and delivery/reconcile_backfill.go
// backfillRuns read it by step and scope) and the github_rate_limits rows, then the harness clock,
// and marks the reading on gh, the stand-in the next pass reads.
func identifierReconcilePassStart(t *testing.T, s *identifierRoleStack, scopes identifierPassScopes, gh identifierPassStandIn) *identifierPassRecord {
	t.Helper()
	ctx := context.Background()
	var deployRepo, deployPath, prPath string
	var authors, excluded []string
	if err := s.Pool.QueryRow(ctx, `select deploy_repo, deploy_workflow_path, pr_checks_workflow_path, population_authors, excluded_repos
		from delivery_settings where singleton`).Scan(&deployRepo, &deployPath, &prPath, &authors, &excluded); err != nil {
		t.Fatalf("%s read the delivery settings a reconcile pass reads: %v", s.Role, err)
	}
	steps := identifierPassSteps(deployRepo, deployPath, prPath, authors, excluded, scopes)
	for index := range steps {
		step := &steps[index]
		if step.Backfill != nil {
			row, err := identifierBackfillRowOf(ctx, s.Pool, step.Step, step.ProgressScope)
			if err != nil {
				t.Fatalf("%s read %s progress: %v", s.Role, step.Step, err)
			}
			step.Backfill.Before = row
			continue
		}
		var through time.Time
		err := s.Pool.QueryRow(ctx, `select through from delivery_reconcile_progress where step = $1 and scope = $2`,
			step.Step, step.ProgressScope).Scan(&through)
		switch {
		case err == nil:
			step.Through = &through
		case !errors.Is(err, pgx.ErrNoRows):
			t.Fatalf("%s read %s progress: %v", s.Role, step.Step, err)
		}
	}
	limits, err := identifierRateLimitRows(ctx, s.Pool)
	if err != nil {
		t.Fatalf("%s read github_rate_limits before the pass: %v", s.Role, err)
	}
	record := &identifierPassRecord{role: s.Role, steps: steps, limitsBefore: limits, gh: gh, pool: s.Pool}
	record.started = identifierReadHarnessClock()
	gh.mark(record.started)
	return record
}

// identifierBackfillRowOf is the runs backfill row readBackfillProgress reads (delivery/store.go):
// step's under scope with a began_at, nil where there is none.
func identifierBackfillRowOf(ctx context.Context, pool *pgxpool.Pool, step, scope string) (*identifierBackfillRow, error) {
	var row identifierBackfillRow
	err := pool.QueryRow(ctx, `select through, began_at from delivery_reconcile_progress where step = $1 and scope = $2 and began_at is not null`,
		step, scope).Scan(&row.Through, &row.BeganAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// identifierRateLimitRows is each scope's github_rate_limits.updated_at, the column a held
// request's text names (githubapp/deliveries.go:186, ratelimit.Store.Wait).
func identifierRateLimitRows(ctx context.Context, pool *pgxpool.Pool) (map[string]time.Time, error) {
	rows, err := pool.Query(ctx, `select scope, updated_at from github_rate_limits`)
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for rows.Next() {
		var scope string
		var updated time.Time
		if err := rows.Scan(&scope, &updated); err != nil {
			rows.Close()
			return nil, err
		}
		out[scope] = updated
	}
	return out, rows.Err()
}

// launched names the process s now runs as the record's, and leaves the record to s's stop to
// settle while s's pool is open.
func (r *identifierPassRecord) launched(s *identifierRoleStack) {
	r.process, r.alignment = s.Process, s.ClockAlignment
	s.passes = append(s.passes, r)
}

// identifierProcessOutputs holds, by process, the lines of each Dispatch process whose output the
// harness observes (identifierObserveOutput).
var identifierProcessOutputs sync.Map

type identifierOutputLines struct {
	mu    sync.Mutex
	lines []identifierPassOutput
}

// identifierObserveOutput records each line process writes to its output pipe with the harness
// reading taken inside the pipe's write of that line. A line written before the call holds the
// reading of the call, which is after the line arrived.
func identifierObserveOutput(process *dispatchProcess) {
	received := &identifierOutputLines{}
	identifierProcessOutputs.Store(process, received)
	process.Output.Observe(func(line string) {
		receipt := identifierReadHarnessClock()
		received.mu.Lock()
		received.lines = append(received.lines, identifierPassOutput{Line: line, Receipt: receipt})
		received.mu.Unlock()
	})
}

// identifierOutputsOf is every line identifierObserveOutput recorded of process, none for a process
// the harness did not observe.
func identifierOutputsOf(process *dispatchProcess) []identifierPassOutput {
	value, ok := identifierProcessOutputs.Load(process)
	if !ok {
		return nil
	}
	received := value.(*identifierOutputLines)
	received.mu.Lock()
	defer received.mu.Unlock()
	return slices.Clone(received.lines)
}

// pass is the record's witness. The process must have exited, so its log is whole, and have run
// exactly one leased reconcile pass (duty.Exclusive logs each pass that ran or that a shutdown cut
// short), or, for a record of a window, exactly one inside that window (passesRanError): the launch,
// or the window's opening, bounds that pass's sample below, and above it the first request the
// stand-in received from the record's start until the next mark that the pass's own steps send
// after the sample (identifierPassStepKey), the merged search or a listing of one of its steps'
// workflows, or the harness's receipt of the pass's first step failure line where that came first
// (identifierOnePassOf, identifierObserveOutput).
func (r *identifierPassRecord) pass() *identifierReconcilePass {
	gap := func(format string, args ...any) *identifierReconcilePass {
		return &identifierReconcilePass{Gap: r.role + " " + fmt.Sprintf(format, args...)}
	}
	if r.settled != nil {
		return r.settled
	}
	if r.gh == nil || r.process == nil {
		return gap("reconcile pass was never launched")
	}
	select {
	case <-r.process.Exited:
	default:
		return gap("process pid=%d has not exited, so its passes are not all known", r.process.Cmd.Process.Pid)
	}
	if err := r.passesRanError(); err != nil {
		return gap("%v", err)
	}
	steps := slices.Clone(r.steps)
	for index := range steps {
		before := steps[index].Backfill
		if before == nil {
			continue
		}
		after, err := identifierBackfillRowOf(context.Background(), r.pool, steps[index].Step, steps[index].ProgressScope)
		if err != nil {
			return gap("read the %s row its pass left: %v", steps[index].Step, err)
		}
		steps[index].Backfill = &identifierBackfillRows{Before: before.Before, After: after}
	}
	after, err := identifierRateLimitRows(context.Background(), r.pool)
	if err != nil {
		return gap("read the github_rate_limits rows its pass left: %v", err)
	}
	limits := map[string]identifierLimitRows{}
	for scope, updated := range r.limitsBefore {
		limits[scope] = identifierLimitRows{Before: &updated}
	}
	for scope, updated := range after {
		rows := limits[scope]
		rows.After = &updated
		limits[scope] = rows
	}
	pass := &identifierReconcilePass{Steps: steps, Limits: limits, DispatchPID: r.process.Cmd.Process.Pid, Alignment: r.alignment}
	r.bound(pass, r.gh.passRequests(r.started))
	return pass
}

// passesRanError is why the record holds other than exactly one reconcile pass, nil where it holds
// one: among the pass lines of its process's whole log, or, for a record of a window, among those
// that reached the harness inside the window (outputs).
func (r *identifierPassRecord) passesRanError() error {
	if r.until == nil {
		ran := len(r.process.logLines("dispatch duty: leased pass ran", "lease=delivery-reconcile")) +
			len(r.process.logLines("dispatch duty: leased pass cut short by shutdown", "lease=delivery-reconcile"))
		if ran != 1 {
			return fmt.Errorf("process pid=%d ran %d reconcile passes, so the stand-in's receipts are not one pass's", r.process.Cmd.Process.Pid, ran)
		}
		return nil
	}
	ran := 0
	for _, output := range r.outputs() {
		if holdsAll(output.Line, "dispatch duty: leased pass ran", "lease=delivery-reconcile") ||
			holdsAll(output.Line, "dispatch duty: leased pass cut short by shutdown", "lease=delivery-reconcile") {
			ran++
		}
	}
	if ran != 1 {
		return fmt.Errorf("process ran %d reconcile passes from the record's start until its window closed, so the stand-in's receipts are not one pass's", ran)
	}
	return nil
}

// outputs is every line of the record's process the harness received (identifierOutputsOf), or,
// for a record of a window, those it received from the record's start until the window closed.
func (r *identifierPassRecord) outputs() []identifierPassOutput {
	outputs := identifierOutputsOf(r.process)
	if r.until == nil {
		return outputs
	}
	return slices.DeleteFunc(outputs, func(output identifierPassOutput) bool {
		return output.Receipt.Mono < r.started.Mono || output.Receipt.Mono > r.until.Mono
	})
}

// bound gives pass the bounds of its sample from requests, those the stand-in received from the
// record's start until the next mark, and from the process's output (identifierOnePassOf, outputs).
func (r *identifierPassRecord) bound(pass *identifierReconcilePass, requests []identifierStandInRequest) {
	one := identifierOnePassOf(r.started, identifierStepRequests(pass.Steps, requests), r.outputs())
	pass.Lower, pass.Upper, pass.LowerSource, pass.UpperSource, pass.Gap = one.Lower, one.Upper, one.LowerSource, one.UpperSource, one.Gap
	if r.until != nil && pass.Gap == "" {
		pass.LowerSource = "the harness reading as the pass's window opened, before the window gave the lease back"
	}
}

// witnessWith is the record's witness had the stand-in received requests from the record's launch
// until the next launch in place of the requests it did: bound as pass() bounds it, over the rows
// and the process its witness read. A witness with a gap stays as it is.
func (r *identifierPassRecord) witnessWith(requests []identifierStandInRequest) *identifierReconcilePass {
	witness := *r.pass()
	if witness.Gap == "" {
		r.bound(&witness, requests)
	}
	return &witness
}

// log writes the record's witness, with the product source of each window its steps walk, and
// each request the stand-in received from the record's launch until the next launch, which
// attributes the request to the record's pass (identifierPassRequestLines), once for each record.
func (r *identifierPassRecord) log(t *testing.T) {
	t.Helper()
	r.logged.Do(func() {
		pass := r.pass()
		if pass.Gap != "" {
			t.Logf("reconcile pass of %s: %s", r.role, pass.Gap)
		} else {
			t.Logf("reconcile pass of %s: %s; %s", r.role, pass.summary(nil), pass.sinceSource())
		}
		if r.gh == nil || r.process == nil {
			return
		}
		requests := r.gh.passRequests(r.started)
		t.Logf("reconcile pass requests of %s: %d from the launch at %s until the next launch", r.role, len(requests), r.started.Wall.Format(time.RFC3339Nano))
		for _, line := range identifierPassRequestLines(fmt.Sprintf("pass pid=%d", r.process.Cmd.Process.Pid), r.steps, r.started, requests) {
			t.Logf("reconcile pass request of %s: %s", r.role, line)
		}
	})
}

// identifierDerivedFacts is what one observation captured that the comparison derives bindings
// from: each live frame a table row holds, by the row column's path, the reconcile pass whose
// diagnostics each part of the observation holds, by the prefix of its answers', tables' and logs'
// names, and, by a window's answer name, the reconcile pass the case names as the one that ran
// inside it and the earlier ones whose writes it found.
type identifierDerivedFacts struct {
	mu      sync.Mutex
	frames  map[string]*identifierLiveFrame
	passes  map[string]*identifierPassRecord
	windows map[string]identifierWindowPassRecords
}

type identifierWindowPassRecords struct {
	pass   *identifierPassRecord
	priors map[string]*identifierPassRecord
}

type identifierDerivedKey struct {
	role  string
	start time.Time
}

var identifierDerivedRegistry sync.Map

func identifierDerivedOf(t *testing.T, obs *r4Observation) *identifierDerivedFacts {
	key := identifierDerivedKey{obs.Role, obs.Window.Start}
	facts, loaded := identifierDerivedRegistry.LoadOrStore(key, &identifierDerivedFacts{frames: map[string]*identifierLiveFrame{},
		passes: map[string]*identifierPassRecord{}, windows: map[string]identifierWindowPassRecords{}})
	if !loaded && t != nil {
		t.Cleanup(func() { identifierDerivedRegistry.Delete(key) })
	}
	return facts.(*identifierDerivedFacts)
}

// identifierObserveLiveFrame records that obs's table column at location holds frame, and checks
// each mapped clock value of frame against its witness now, as every other live capture does
// (identifierLiveFrame.clocks): a run that compares nothing binds none of them, and a retained
// snapshot whose original computation was not witnessed, or a recomputed one, must fail there too.
func identifierObserveLiveFrame(t *testing.T, obs *r4Observation, location string, frame *identifierLiveFrame) {
	t.Helper()
	label := obs.Role + " " + location
	clocks, err := frame.clocks()
	if err != nil {
		t.Errorf("%s: %v", label, err)
	}
	identifierRequireWitnessed(t, label, frame.Raw, clocks)
	facts := identifierDerivedOf(t, obs)
	facts.mu.Lock()
	defer facts.mu.Unlock()
	facts.frames[location] = frame
}

// identifierObservePass records that the diagnostics obs holds under names beginning with prefix
// were written by record's pass.
func identifierObservePass(t *testing.T, obs *r4Observation, prefix string, record *identifierPassRecord) {
	facts := identifierDerivedOf(t, obs)
	facts.mu.Lock()
	defer facts.mu.Unlock()
	facts.passes[prefix] = record
}

// identifierObservePassWindow records that record's pass is the one that ran inside the window obs
// holds as answer (r4ObserveWindow), whose calls and rows' images after it then bind the times they
// print through it, and, by table name, the earlier pass whose writes its rows' images before it
// hold, "" naming it for every table priors names no pass for; those images' times bind through
// that pass (identifierComparisonConfig.EffectPasses, EffectPriorPasses). A table's own entry is
// there for a pass whose write of that table was refused, so its rows hold an earlier pass's. A
// window the case names no pass for binds none: a prefix that names a pass's diagnostics
// (identifierObservePass) can cover a window another pass ran in.
func identifierObservePassWindow(t *testing.T, obs *r4Observation, answer string, record *identifierPassRecord, priors map[string]*identifierPassRecord) {
	facts := identifierDerivedOf(t, obs)
	facts.mu.Lock()
	defer facts.mu.Unlock()
	facts.windows[answer] = identifierWindowPassRecords{record, priors}
}

// windowPasses is the pass the case named as the one that ran inside answer's window, nil where it
// named none, and by table the passes whose writes the window found (identifierObservePassWindow).
func (f *identifierDerivedFacts) windowPasses(answer string, resolved map[*identifierPassRecord]*identifierReconcilePass) (*identifierReconcilePass, map[string]*identifierReconcilePass) {
	f.mu.Lock()
	records := f.windows[answer]
	f.mu.Unlock()
	witness := func(record *identifierPassRecord) *identifierReconcilePass {
		if record == nil {
			return nil
		}
		if resolved[record] == nil {
			resolved[record] = record.pass()
		}
		return resolved[record]
	}
	var priors map[string]*identifierReconcilePass
	for table, record := range records.priors {
		if priors == nil {
			priors = map[string]*identifierReconcilePass{}
		}
		priors[table] = witness(record)
	}
	return witness(records.pass), priors
}

// passFor is the pass of the longest recorded prefix of name, nil where none is.
func (f *identifierDerivedFacts) passFor(name string, resolved map[*identifierPassRecord]*identifierReconcilePass) *identifierReconcilePass {
	f.mu.Lock()
	defer f.mu.Unlock()
	var record *identifierPassRecord
	best := -1
	for prefix, candidate := range f.passes {
		if strings.HasPrefix(name, prefix) && len(prefix) > best {
			record, best = candidate, len(prefix)
		}
	}
	if record == nil {
		return nil
	}
	if resolved[record] == nil {
		resolved[record] = record.pass()
	}
	return resolved[record]
}

// identifierDerivedConfig adds to cfg, the comparison of left with right, a binding of each value
// the two sides derive from a witnessed generating operation: the mapped clock values and revisions
// of every live frame a table row holds, through each side's frame and witness, and every
// diagnostic or request target that prints a reconcile or created window, through the pass that
// wrote it on each side, found by its answer's, table row's or log stream's name. A window the
// case names a pass for on either side (identifierObservePassWindow) takes the two sides' named
// passes (identifierComparisonConfig.EffectPasses), through which its rows and calls bind theirs.
func identifierDerivedConfig(t *testing.T, cfg *r4ComparisonConfig, left, right *r4Observation) {
	t.Helper()
	lf, rf := identifierDerivedOf(t, left), identifierDerivedOf(t, right)
	if cfg.TableTimestamps == nil {
		cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	}
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	if cfg.LogRunScopedAttrs == nil {
		cfg.LogRunScopedAttrs = map[string]func(string, string) error{}
	}
	frames := func(facts *identifierDerivedFacts) map[string]*identifierLiveFrame {
		facts.mu.Lock()
		defer facts.mu.Unlock()
		return maps.Clone(facts.frames)
	}
	lframes, rframes := frames(lf), frames(rf)
	locations := sortedMapKeys(lframes, rframes)
	for _, location := range locations {
		lframe, rframe := lframes[location], rframes[location]
		clocksOf := func(side string, frame *identifierLiveFrame) map[string]identifierClockValue {
			if frame == nil {
				return nil
			}
			clocks, err := frame.clocks()
			if err != nil {
				t.Logf("live frame %s %s: %v", side, location, err)
			}
			return identifierRerootedClocks(clocks, "$", location)
		}
		lclocks, rclocks := clocksOf(left.Role, lframe), clocksOf(right.Role, rframe)
		for _, path := range sortedMapKeys(lclocks, rclocks) {
			l, lok := lclocks[path]
			r, rok := rclocks[path]
			mapped := l.identifierMappedClock
			if !lok {
				mapped = r.identifierMappedClock
			}
			if lok && rok && l.identifierMappedClock != r.identifierMappedClock {
				t.Errorf("live frame %s: %s and %s name different producers for %s", location, left.Role, right.Role, path)
			}
			cfg.TableTimestamps[path] = identifierTimestampBinding{Mapped: &mapped, LeftWitness: l.Witness, RightWitness: r.Witness}
		}
		var lraw, rraw []byte
		kind := ""
		if lframe != nil {
			lraw, kind = lframe.Raw, lframe.View.Kind
		}
		if rframe != nil {
			rraw, kind = rframe.Raw, rframe.View.Kind
		}
		for field := range identifierLiveRevisedFields[kind] {
			cfg.TableTimestamps[location+".revs.fields."+field] = identifierLiveRevisionBinding(kind, field, lraw, rraw)
		}
	}

	resolved := map[*identifierPassRecord]*identifierReconcilePass{}
	fragment := func(name string) identifierTimestampBinding {
		return identifierFragmentBinding(lf.passFor(name, resolved), rf.passFor(name, resolved))
	}
	for _, name := range sortedMapKeys(left.Answers, right.Answers) {
		found := map[string]bool{}
		for _, side := range []*r4Observation{left, right} {
			if value, err := decodeStrictJSON(side.Answers[name].Body); err == nil {
				identifierFragmentPaths("$", value, found)
			}
		}
		lPass, lPriors := lf.windowPasses(name, resolved)
		rPass, rPriors := rf.windowPasses(name, resolved)
		windowed := lPass != nil || rPass != nil
		if len(found) == 0 && !windowed {
			continue
		}
		answerCfg := cfg.AnswerConfigs[name]
		if answerCfg.TimestampPaths == nil {
			answerCfg.TimestampPaths = map[string]identifierTimestampBinding{}
		}
		for path := range found {
			answerCfg.TimestampPaths[path] = fragment(name)
		}
		answerCfg.EffectPasses = [2]*identifierReconcilePass{lPass, rPass}
		answerCfg.EffectPriorPasses = [2]map[string]*identifierReconcilePass{lPriors, rPriors}
		cfg.AnswerConfigs[name] = answerCfg
	}
	for _, table := range sortedMapKeys(left.Tables, right.Tables) {
		found := map[string]string{}
		for _, side := range []*r4Observation{left, right} {
			for _, row := range side.Tables[table] {
				name := fmt.Sprintf("%s[%s]", table, row.Key)
				paths := map[string]bool{}
				identifierFragmentPaths("table:"+name, row.Columns, paths)
				for path := range paths {
					found[path] = name
				}
			}
		}
		for path, name := range found {
			cfg.TableTimestamps[path] = fragment(name)
		}
	}
	for _, stream := range sortedMapKeys(left.Logs, right.Logs) {
		attrs := map[string]bool{}
		for _, side := range []*r4Observation{left, right} {
			for _, entry := range side.Logs[stream] {
				for attr, value := range entry.Attrs {
					if text, ok := value.(string); ok && identifierPrintsPassValue(text) {
						attrs[attr] = true
					}
				}
			}
		}
		for attr := range attrs {
			cfg.LogRunScopedAttrs[stream+"."+attr] = identifierFragmentLogCheck(lf.passFor(stream, resolved), rf.passFor(stream, resolved))
		}
	}
	records := map[*identifierPassRecord]bool{}
	for _, facts := range []*identifierDerivedFacts{lf, rf} {
		facts.mu.Lock()
		for _, record := range facts.passes {
			records[record] = true
		}
		for _, window := range facts.windows {
			for _, record := range slices.Concat([]*identifierPassRecord{window.pass}, slices.Collect(maps.Values(window.priors))) {
				if record != nil {
					records[record] = true
				}
			}
		}
		facts.mu.Unlock()
	}
	for _, record := range slices.SortedFunc(maps.Keys(records), func(a, b *identifierPassRecord) int { return cmp.Compare(a.started.Mono, b.started.Mono) }) {
		record.log(t)
	}
}

// r4PreparedCompareWitnessed is r4PreparedCompare with the values each comparison derives from a
// witnessed generating operation bound on both sides (identifierDerivedConfig). With no B, the
// head's comparison is W's (r4PreparedCompare), so W's and the head's are bound.
func r4PreparedCompareWitnessed(t *testing.T, caseID string, w, wBase, b, h *r4Observation, wToB, bToH r4ComparisonConfig) {
	t.Helper()
	switch {
	case b != nil:
		identifierDerivedConfig(t, &bToH, b, h)
		if w != nil {
			base := wBase
			if base == nil {
				base = b
			}
			identifierDerivedConfig(t, &wToB, w, base)
		}
	case w != nil:
		identifierDerivedConfig(t, &bToH, w, h)
	}
	r4PreparedCompare(t, caseID, w, wBase, b, h, wToB, bToH)
}

// r4NativeAssertCompareTripleWitnessed is r4NativeAssertCompareTriple with the values each
// comparison derives from a witnessed generating operation bound on both sides
// (identifierDerivedConfig). With no B, W's and the head's are bound.
func r4NativeAssertCompareTripleWitnessed(t *testing.T, caseID string, w, b *r4Observation, h r4Observation, wToB, bToH r4ComparisonConfig) {
	t.Helper()
	switch {
	case b != nil:
		identifierDerivedConfig(t, &bToH, b, &h)
		if w != nil {
			identifierDerivedConfig(t, &wToB, w, b)
		}
	case w != nil:
		identifierDerivedConfig(t, &bToH, w, &h)
	}
	r4NativeAssertCompareTriple(t, caseID, w, b, h, wToB, bToH)
}

// identifierWrongPassControls checks a case's pass witnesses as r4NativeWorkflowViewControls checks
// a view: left and right, a window text each side's pass wrote, must bind through the passes lp and
// rp witnessed (identifierFragmentBound), and must be refused once the earliest request a step of
// lp's pass sent is attributed to the wrong pass: reattributed to rp's, whose process launched
// after lp's sent it, or moved before lp's launch, out of its own pass's [L, U].
func identifierWrongPassControls(t *testing.T, caseID, left, right string, lp, rp *identifierPassRecord) {
	t.Helper()
	if _, source, err := identifierFragmentBound(left, right, lp.pass(), rp.pass()); err != nil || source == "" {
		t.Errorf("%s: the wrong-pass control's texts do not bind through the passes the case witnessed, so it controls nothing: %v", caseID, err)
		return
	}
	lrequests, rrequests := lp.gh.passRequests(lp.started), rp.gh.passRequests(rp.started)
	steps := identifierStepRequests(lp.steps, lrequests)
	if len(steps) < 2 {
		t.Errorf("%s: %s's pass sent %d step requests; the wrong-pass control moves one of at least two", caseID, lp.role, len(steps))
		return
	}
	earliest := slices.MinFunc(steps, func(a, b identifierStandInRequest) int { return cmp.Compare(a.Receipt.Mono, b.Receipt.Mono) })
	if earliest.Receipt.Mono >= rp.started.Mono {
		t.Errorf("%s: %s's process launched before %s's pass sent its earliest step request, so attributing that request to the later pass controls nothing",
			caseID, rp.role, lp.role)
		return
	}
	without := slices.DeleteFunc(slices.Clone(lrequests), func(request identifierStandInRequest) bool { return request == earliest })
	moved := earliest
	moved.Receipt.Wall, moved.Receipt.Mono = lp.started.Wall.Add(-time.Millisecond), lp.started.Mono-time.Millisecond
	for _, control := range []struct {
		name, side string
		lp, rp     *identifierReconcilePass
	}{
		{"reattributed to the other process's pass", "right", lp.witnessWith(without), rp.witnessWith(append(slices.Clone(rrequests), earliest))},
		{"moved before its pass's launch", "left", lp.witnessWith(append(slices.Clone(without), moved)), rp.pass()},
	} {
		_, _, err := identifierFragmentBound(left, right, control.lp, control.rp)
		if err == nil || !strings.HasPrefix(err.Error(), control.side+" its pass has no witness") {
			t.Errorf("%s: the earliest step request of %s's pass %s gave %v; want the %s pass witness refused", caseID, lp.role, control.name, err, control.side)
			continue
		}
		t.Logf("wrong-pass control case=%s: the earliest step request of %s's pass (key=%q received %s) %s: refused: %v",
			caseID, lp.role, earliest.Key, earliest.Receipt.Wall.Format(time.RFC3339Nano), control.name, err)
	}
}

func TestIdentifierDerivedConfigBindsOnlyTheNamedWindowsPass(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	observe := func(role string) *r4Observation {
		window := func() identifierObservedAnswer {
			return identifierObservedAnswer{RequestEffects: &identifierRequestEffectDelta{Tables: map[string][]r4TableRow{}, Probes: map[string]int64{}, Calls: map[string][]map[string]any{}}}
		}
		return &r4Observation{Role: role, Window: identifierTimeWindow{Start: start}, Tables: map[string][]r4TableRow{}, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{},
			Answers: map[string]identifierObservedAnswer{"window:prior pass": window(), "window:failing pass": window(), "window:read": window()}}
	}
	left, right := observe("named-window-control-B"), observe("named-window-control-H")
	for _, obs := range []*r4Observation{left, right} {
		// The prior pass's prefix covers every name, as a case that names its diagnostics by no
		// prefix records it; the failing pass, which ran in a window of its own, is named for that
		// window alone, and the prior pass as the one whose writes that window found.
		prior, failing := &identifierPassRecord{role: obs.Role + " prior"}, &identifierPassRecord{role: obs.Role + " failing"}
		identifierObservePass(t, obs, "", prior)
		identifierObservePassWindow(t, obs, "window:prior pass", prior, nil)
		identifierObservePassWindow(t, obs, "window:failing pass", failing, map[string]*identifierPassRecord{"": prior})
	}
	var cfg r4ComparisonConfig
	identifierDerivedConfig(t, &cfg, left, right)
	// An unlaunched record's witness is a gap that names its record's role.
	took := func(passes [2]*identifierReconcilePass, pass string) bool {
		return passes[0] != nil && passes[1] != nil && strings.HasPrefix(passes[0].Gap, "named-window-control-B "+pass+" ") &&
			strings.HasPrefix(passes[1].Gap, "named-window-control-H "+pass+" ")
	}
	if passes := cfg.AnswerConfigs["window:prior pass"].EffectPasses; !took(passes, "prior") {
		t.Errorf("the prior pass's window did not take the prior pass: %+v", passes)
	}
	if passes := cfg.AnswerConfigs["window:failing pass"].EffectPasses; !took(passes, "failing") {
		t.Errorf("the failing pass's window did not take the failing pass, though the prior pass's prefix covers its name: %+v", passes)
	}
	if priors := cfg.AnswerConfigs["window:failing pass"].EffectPriorPasses; !took([2]*identifierReconcilePass{priors[0][""], priors[1][""]}, "prior") {
		t.Errorf("the failing pass's window did not take the prior pass as the one whose writes it found: %+v", priors)
	}
	if priors := cfg.AnswerConfigs["window:prior pass"].EffectPriorPasses; priors[0] != nil || priors[1] != nil {
		t.Errorf("a window the case named no earlier pass for took one: %+v", priors)
	}
	if passes := cfg.AnswerConfigs["window:read"].EffectPasses; passes[0] != nil || passes[1] != nil {
		t.Error("a window the case named no pass for took the pass a prefix of its name names")
	}
}

// TestIdentifierWindowPassRecordHoldsOnlyItsWindowsPass holds a record of a window (closeWindow) to
// the pass lines its process logged from the record's start until the window closed
// (passesRanError, bound): the passes the process ran before the record started, a step failure
// line among them, are none of its own, so its one pass inside the window binds its sample between
// the record's start and that pass's first step request, and a pass logged after the window closed
// is not its own either; a second pass inside the window, or none, fails the record.
func TestIdentifierWindowPassRecordHoldsOnlyItsWindowsPass(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 12, 16, 2, 0, 0, 0, time.UTC)
	at := func(offset time.Duration) identifierClockReading {
		return identifierClockReading{Source: identifierHarnessClockSource, Wall: base.Add(offset), Mono: offset}
	}
	output := func(offset time.Duration, rest string) identifierPassOutput {
		return identifierPassOutput{Receipt: at(offset), Line: "time=" + base.Add(offset).Format(time.RFC3339Nano) + " " + rest}
	}
	ran := func(offset time.Duration) identifierPassOutput {
		return output(offset, `level=INFO msg="dispatch duty: leased pass ran" lease=delivery-reconcile`)
	}
	// The stack's own loop ran passes as its process booted, before the stack held the reconcile's
	// lease, one of them failing a step; the record starts at 10 s as its window opens, and the
	// window closes at 20 s.
	boot := []identifierPassOutput{ran(time.Second), output(1500*time.Millisecond, `level=ERROR msg="dispatch delivery: close pull requests" error="boot"`), ran(2 * time.Second)}
	start, end := at(10*time.Second), at(20*time.Second)
	record := func(outputs []identifierPassOutput) *identifierPassRecord {
		lines := make([]string, len(outputs))
		for index, line := range outputs {
			lines[index] = line.Line
		}
		process := identifierExitedProcess(lines...)
		identifierProcessOutputs.Store(process, &identifierOutputLines{lines: outputs})
		t.Cleanup(func() { identifierProcessOutputs.Delete(process) })
		return &identifierPassRecord{role: "W-d27-prclose", started: start, until: &end, process: process,
			steps: []identifierReconcileStep{{Scope: "search merged PRs for acme/d27-prclose", Step: "merged_pull_requests/installation/1"}}}
	}
	requests := []identifierStandInRequest{{Key: "search", Receipt: at(12 * time.Second)}}

	one := record(slices.Concat(boot, []identifierPassOutput{ran(15 * time.Second), ran(25 * time.Second)}))
	if err := one.passesRanError(); err != nil {
		t.Fatalf("the window's one pass, between the boot passes and one after the window closed, is not the record's one pass: %v", err)
	}
	witness := &identifierReconcilePass{Steps: one.steps}
	one.bound(witness, requests)
	if witness.Gap != "" || witness.Lower.Mono != start.Mono || witness.Upper.Mono != requests[0].Receipt.Mono {
		t.Errorf("the window's one pass binds %+v, want its sample between the record's start and its first step request, bound by no boot pass's line", witness)
	}
	for name, outputs := range map[string][]identifierPassOutput{
		"a second pass inside the window": slices.Concat(boot, []identifierPassOutput{ran(15 * time.Second), ran(18 * time.Second)}),
		"no pass inside the window":       boot,
	} {
		if err := record(outputs).passesRanError(); err == nil {
			t.Errorf("%s: the record holds one pass", name)
		}
	}
}
