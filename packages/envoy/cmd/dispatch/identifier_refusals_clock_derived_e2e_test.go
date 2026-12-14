//go:build e2e

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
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
// stored then, which nothing writes until the process starts, so it is what the pass reads, and the
// process. The process's stand-in receipts and its log, both whole once it has exited, give the
// rest (pass).
type identifierPassRecord struct {
	role      string
	started   identifierClockReading
	steps     []identifierReconcileStep
	process   *dispatchProcess
	alignment *identifierProcessAlignment
	gh        *r4PreparedReconcileGitHub
}

// identifierReconcilePassStart reads, while no process serves s's database, each windowed step's
// stored progress (delivery/reconcile.go stepSince reads it by step and scope), then the harness
// clock, and marks the reading on gh, the stand-in the next process reads.
func identifierReconcilePassStart(t *testing.T, s *r4PreparedStack, gh *r4PreparedReconcileGitHub) *identifierPassRecord {
	t.Helper()
	ctx := context.Background()
	var deployRepo, deployPath, prPath string
	var authors, excluded []string
	if err := s.Pool.QueryRow(ctx, `select deploy_repo, deploy_workflow_path, pr_checks_workflow_path, population_authors, excluded_repos
		from delivery_settings where singleton`).Scan(&deployRepo, &deployPath, &prPath, &authors, &excluded); err != nil {
		t.Fatalf("%s read the delivery settings a reconcile pass reads: %v", s.Role, err)
	}
	// The stand-in's App has one installation, 1, covering the deploy repository alone
	// (r4PreparedReconcileOrdinary), which the merged search names by its repositories.
	steps := []identifierReconcileStep{{
		Scope: "search merged PRs for " + r4PreparedDeployRepo, Step: "merged_pull_requests/installation/1",
		ProgressScope: fmt.Sprintf("authors=%s excluded=%s deploy=%s", strings.Join(authors, ","), strings.Join(excluded, ","), deployRepo),
	}, {
		Scope: deployPath + " workflow runs for " + deployRepo, Step: "runs/deploy", ProgressScope: deployRepo + " " + deployPath,
	}}
	if prPath != deployPath {
		steps = append(steps, identifierReconcileStep{Scope: prPath + " workflow runs for " + deployRepo, Step: "runs/pr_checks", ProgressScope: deployRepo + " " + prPath})
	}
	for index := range steps {
		var through time.Time
		err := s.Pool.QueryRow(ctx, `select through from delivery_reconcile_progress where step = $1 and scope = $2`,
			steps[index].Step, steps[index].ProgressScope).Scan(&through)
		switch {
		case err == nil:
			steps[index].Through = &through
		case !errors.Is(err, pgx.ErrNoRows):
			t.Fatalf("%s read %s progress: %v", s.Role, steps[index].Step, err)
		}
	}
	record := &identifierPassRecord{role: s.Role, steps: steps, gh: gh}
	record.started = identifierReadHarnessClock()
	gh.mark(record.started)
	return record
}

// launched names the process s now runs as the record's.
func (r *identifierPassRecord) launched(s *r4PreparedStack) {
	r.process, r.alignment = s.Process, s.ClockAlignment
}

// identifierReconcileStandInKeys are the stand-in endpoints a delivery reconcile pass reads; the
// webhook redelivery loop's deliveries listing is no part of one.
var identifierReconcileStandInKeys = map[string]bool{
	"install": true, "app_installations": true, "installation_repositories": true, "access_tokens": true,
	"graphql": true, "deploy_runs": true, "pr_runs": true,
}

// pass is the record's witness. The process must have exited, so its log is whole, and have run
// exactly one leased reconcile pass (duty.Exclusive logs each pass that ran or that a shutdown cut
// short): every reconcile request the stand-in received from the launch until the next process's is
// then that pass's, the launch bounds its sample below, and its first receipt above.
func (r *identifierPassRecord) pass() *identifierReconcilePass {
	gap := func(format string, args ...any) *identifierReconcilePass {
		return &identifierReconcilePass{Gap: r.role + " " + fmt.Sprintf(format, args...)}
	}
	if r.gh == nil || r.process == nil {
		return gap("reconcile pass was never launched")
	}
	select {
	case <-r.process.Exited:
	default:
		return gap("process pid=%d has not exited, so its passes are not all known", r.process.Cmd.Process.Pid)
	}
	ran := len(r.process.logLines("dispatch duty: leased pass ran", "lease=delivery-reconcile")) +
		len(r.process.logLines("dispatch duty: leased pass cut short by shutdown", "lease=delivery-reconcile"))
	if ran != 1 {
		return gap("process pid=%d ran %d reconcile passes, so the stand-in's receipts are not one pass's", r.process.Cmd.Process.Pid, ran)
	}
	passes := identifierReconcilePassesOf(r.started, [][]identifierStandInRequest{r.gh.passRequests(r.started)})
	pass := &passes[0]
	pass.Steps, pass.DispatchPID, pass.Alignment = r.steps, r.process.Cmd.Process.Pid, r.alignment
	return pass
}

// identifierDerivedFacts is what one observation captured that the comparison derives bindings
// from: each live frame a table row holds, by the row column's path, and the reconcile pass whose
// diagnostics each part of the observation holds, by the prefix of its answers', tables' and logs'
// names.
type identifierDerivedFacts struct {
	mu     sync.Mutex
	frames map[string]*identifierLiveFrame
	passes map[string]*identifierPassRecord
}

type identifierDerivedKey struct {
	role  string
	start time.Time
}

var identifierDerivedRegistry sync.Map

func identifierDerivedOf(t *testing.T, obs *r4Observation) *identifierDerivedFacts {
	key := identifierDerivedKey{obs.Role, obs.Window.Start}
	facts, loaded := identifierDerivedRegistry.LoadOrStore(key, &identifierDerivedFacts{frames: map[string]*identifierLiveFrame{}, passes: map[string]*identifierPassRecord{}})
	if !loaded && t != nil {
		t.Cleanup(func() { identifierDerivedRegistry.Delete(key) })
	}
	return facts.(*identifierDerivedFacts)
}

// identifierObserveLiveFrame records that obs's table column at location holds frame.
func identifierObserveLiveFrame(t *testing.T, obs *r4Observation, location string, frame *identifierLiveFrame) {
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

// identifierFragmentPaths adds to found the path of every string under value that prints a
// reconcile window.
func identifierFragmentPaths(path string, value any, found map[string]bool) {
	switch node := value.(type) {
	case string:
		if len(identifierWindowFragments(node)) > 0 {
			found[path] = true
		}
	case map[string]any:
		for key, member := range node {
			identifierFragmentPaths(path+"."+key, member, found)
		}
	case []any:
		for index, member := range node {
			identifierFragmentPaths(fmt.Sprintf("%s[%d]", path, index), member, found)
		}
	}
}

// identifierDerivedConfig adds to cfg, the comparison of left with right, a binding of each value
// the two sides derive from a witnessed generating operation: the mapped clock values and revisions
// of every live frame a table row holds, through each side's frame and witness, and every
// diagnostic that prints a reconcile window, through the pass that wrote it on each side.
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
		if len(found) == 0 {
			continue
		}
		answerCfg := cfg.AnswerConfigs[name]
		if answerCfg.TimestampPaths == nil {
			answerCfg.TimestampPaths = map[string]identifierTimestampBinding{}
		}
		for path := range found {
			answerCfg.TimestampPaths[path] = fragment(name)
		}
		cfg.AnswerConfigs[name] = answerCfg
	}
	for _, table := range sortedMapKeys(left.Tables, right.Tables) {
		found := map[string]bool{}
		for _, side := range []*r4Observation{left, right} {
			for _, row := range side.Tables[table] {
				identifierFragmentPaths(fmt.Sprintf("table:%s[%s]", table, row.Key), row.Columns, found)
			}
		}
		for path := range found {
			cfg.TableTimestamps[path] = fragment(table)
		}
	}
	for _, stream := range sortedMapKeys(left.Logs, right.Logs) {
		attrs := map[string]bool{}
		for _, side := range []*r4Observation{left, right} {
			for _, entry := range side.Logs[stream] {
				for attr, value := range entry.Attrs {
					if text, ok := value.(string); ok && len(identifierWindowFragments(text)) > 0 {
						attrs[attr] = true
					}
				}
			}
		}
		for attr := range attrs {
			cfg.LogRunScopedAttrs[stream+"."+attr] = identifierFragmentLogCheck(lf.passFor(stream, resolved), rf.passFor(stream, resolved))
		}
	}
	for record, pass := range resolved {
		if pass.Gap != "" {
			t.Logf("reconcile pass of %s: %s", record.role, pass.Gap)
			continue
		}
		t.Logf("reconcile pass of %s: %s", record.role, pass.summary(nil))
	}
}

// r4PreparedCompareWitnessed is r4PreparedCompare with the values each comparison derives from a
// witnessed generating operation bound on both sides (identifierDerivedConfig).
func r4PreparedCompareWitnessed(t *testing.T, caseID string, w, wBase, b, h *r4Observation, wToB, bToH r4ComparisonConfig) {
	t.Helper()
	if b != nil {
		identifierDerivedConfig(t, &bToH, b, h)
		if w != nil {
			base := wBase
			if base == nil {
				base = b
			}
			identifierDerivedConfig(t, &wToB, w, base)
		}
	}
	r4PreparedCompare(t, caseID, w, wBase, b, h, wToB, bToH)
}
