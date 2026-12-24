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

func identifierRequireLiveRevisions(t *testing.T, label string, frame *identifierLiveFrame) {
	t.Helper()
	for _, field := range slices.Sorted(maps.Keys(identifierLiveRevisedFields[frame.View.Kind])) {
		if err := identifierLiveRevisionError(frame.Raw, frame.View.Kind, field); err != nil {
			t.Errorf("%s: %v", label, err)
		}
	}
}

func identifierRequireWitnessed(t *testing.T, label string, body []byte, clocks map[string]identifierClockValue) {
	t.Helper()
	if err := identifierWitnessedValuesError(body, clocks); err != nil {
		t.Errorf("%s: %v", label, err)
	}
}

type identifierPassRecord struct {
	role         string
	started      identifierClockReading
	steps        []identifierReconcileStep
	limitsBefore map[string]time.Time
	process      *dispatchProcess
	alignment    *identifierProcessAlignment
	gh           identifierPassStandIn
	pool         *pgxpool.Pool
	until        *identifierClockReading
	settled      *identifierReconcilePass
	logged       sync.Once
}

func (r *identifierPassRecord) closeWindow() {
	end := identifierReadHarnessClock()
	r.until = &end
}

func (r *identifierPassRecord) settle() {
	r.settled = r.pass()
}

type identifierPassStandIn interface {
	mark(at identifierClockReading)
	passRequests(started identifierClockReading) []identifierStandInRequest
}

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

func (l *identifierStandInLaunches) mark(at identifierClockReading) {
	l.launchMu.Lock()
	defer l.launchMu.Unlock()
	l.marks = append(l.marks, at)
}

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

func (r *identifierPassRecord) launched(s *identifierRoleStack) {
	r.process, r.alignment = s.Process, s.ClockAlignment
	s.passes = append(s.passes, r)
}

var identifierProcessOutputs sync.Map

type identifierOutputLines struct {
	mu    sync.Mutex
	lines []identifierPassOutput
}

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

func (r *identifierPassRecord) outputs() []identifierPassOutput {
	outputs := identifierOutputsOf(r.process)
	if r.until == nil {
		return outputs
	}
	return slices.DeleteFunc(outputs, func(output identifierPassOutput) bool {
		return output.Receipt.Mono < r.started.Mono || output.Receipt.Mono > r.until.Mono
	})
}

func (r *identifierPassRecord) bound(pass *identifierReconcilePass, requests []identifierStandInRequest) {
	one := identifierOnePassOf(r.started, identifierStepRequests(pass.Steps, requests), r.outputs())
	pass.Lower, pass.Upper, pass.LowerSource, pass.UpperSource, pass.Gap = one.Lower, one.Upper, one.LowerSource, one.UpperSource, one.Gap
	if r.until != nil && pass.Gap == "" {
		pass.LowerSource = "the harness reading as the pass's window opened, before the window gave the lease back"
	}
}

func (r *identifierPassRecord) witnessWith(requests []identifierStandInRequest) *identifierReconcilePass {
	witness := *r.pass()
	if witness.Gap == "" {
		r.bound(&witness, requests)
	}
	return &witness
}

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

func identifierObservePass(t *testing.T, obs *r4Observation, prefix string, record *identifierPassRecord) {
	facts := identifierDerivedOf(t, obs)
	facts.mu.Lock()
	defer facts.mu.Unlock()
	facts.passes[prefix] = record
}

func identifierObservePassWindow(t *testing.T, obs *r4Observation, answer string, record *identifierPassRecord, priors map[string]*identifierPassRecord) {
	facts := identifierDerivedOf(t, obs)
	facts.mu.Lock()
	defer facts.mu.Unlock()
	facts.windows[answer] = identifierWindowPassRecords{record, priors}
}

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
		prior, failing := &identifierPassRecord{role: obs.Role + " prior"}, &identifierPassRecord{role: obs.Role + " failing"}
		identifierObservePass(t, obs, "", prior)
		identifierObservePassWindow(t, obs, "window:prior pass", prior, nil)
		identifierObservePassWindow(t, obs, "window:failing pass", failing, map[string]*identifierPassRecord{"": prior})
	}
	var cfg r4ComparisonConfig
	identifierDerivedConfig(t, &cfg, left, right)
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
