package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/metrics"
)

// hangingCheck is a store check whose copy never answers: each phase holds until its bound ends,
// then reports every item unavailable. It records when each phase began and what it was given.
type hangingCheck struct {
	mu        sync.Mutex
	phases    []string
	snapshots [][]telemetry.Visibility
	rewrites  int
	open      int
}

func unavailableResult(phase string) telemetry.CheckResult {
	items := map[string]telemetry.CheckItem{}
	for _, item := range telemetry.CheckCopyItems(phase, 0, 1) {
		items[item] = telemetry.CheckItem{State: telemetry.CheckUnavailable}
	}
	return telemetry.CheckResult{Copies: []telemetry.CheckCopy{{Items: items, Duration: time.Minute, Completed: time.Now()}}}
}

func (h *hangingCheck) note(phase string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.phases = append(h.phases, phase)
}

func (h *hangingCheck) Boot(ctx context.Context) telemetry.CheckResult {
	h.note(telemetry.CheckPhaseBoot)
	<-ctx.Done()
	return unavailableResult(telemetry.CheckPhaseBoot)
}

func (h *hangingCheck) Done(_ context.Context, snapshot []telemetry.Visibility, _ error) telemetry.CheckResult {
	h.note(telemetry.CheckPhaseDone)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.snapshots = append(h.snapshots, snapshot)
	return unavailableResult(telemetry.CheckPhaseDone)
}

func (h *hangingCheck) Rewrite(context.Context, ...int) telemetry.CheckResult {
	h.note(telemetry.CheckPhaseRewrite)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rewrites++
	result := telemetry.CheckResult{Copies: []telemetry.CheckCopy{{Items: map[string]telemetry.CheckItem{
		telemetry.CheckRewrite: {State: telemetry.CheckPass, Differences: map[string]float64{}},
	}}}}
	if h.rewrites <= h.open {
		result.Copies[0].Items[telemetry.CheckRewrite] = telemetry.CheckItem{State: telemetry.CheckPartial, Coverage: 1, Differences: map[string]float64{"open": 1}}
	}
	return result
}

func (h *hangingCheck) seen() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.phases)
}

// A copy that never answers holds neither the migrations nor the projects' passes: they run at
// once while the check's boot phase waits out its bound, and the done phase runs after the
// migrations and the first pass after them, with the pass's own read of Dispatch's visibility.
// Control: the done phase does not run before the migrations end.
func TestAnUnansweringCopyDelaysNeitherTheMigrationsNorThePasses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		projects := &listedProjects{named: []string{"acme/a"}}
		check := &hangingCheck{}
		registry := metrics.New()
		gauges := registerStoreCheckGauges(registry, 1)
		refresh := &projectsRefresh{read: projects.read, store: projects, timeout: eventStoreProjectsPassTimeout, current: time.Now(), signals: newStoreCheckSignals()}
		run := newStoreCheckRun(check, gauges, projects.read, refresh.signals)
		var workers sync.WaitGroup
		defer workers.Wait()
		defer stop()
		workers.Go(func() { run.run(ctx) })
		migrated := make(chan time.Time, 1)
		began := time.Now()
		workers.Go(func() {
			keepProjects(ctx, refresh, nil, func(ctx context.Context) bool {
				migrated <- time.Now()
				time.Sleep(time.Minute)
				return true
			})
		})
		synctest.Wait()
		select {
		case at := <-migrated:
			if at.Sub(began) != 0 {
				t.Fatalf("the migrations began %s after the start, want at once", at.Sub(began))
			}
		default:
			t.Fatal("the migrations did not begin while the check's boot phase waited on its copy")
		}
		if got := check.seen(); !slices.Equal(got, []string{telemetry.CheckPhaseBoot}) {
			t.Fatalf("before the migrations ended the check ran %v, want the boot phase alone", got)
		}
		time.Sleep(time.Minute + eventStoreProjectsGap)
		synctest.Wait()
		projects.wantHeld(t, "after the migrations", listing("acme/a"))
		if got := check.seen(); slices.Contains(got, telemetry.CheckPhaseDone) {
			t.Fatalf("the done phase ran while the boot phase still waited: %v", got)
		}
		time.Sleep(storeCheckPhaseTimeout)
		synctest.Wait()
		got := check.seen()
		if !slices.Contains(got, telemetry.CheckPhaseDone) || !slices.Contains(got, telemetry.CheckPhaseRewrite) {
			t.Fatalf("after the boot phase's bound the check ran %v, want the done and rewrite phases", got)
		}
		check.mu.Lock()
		snapshots := slices.Clone(check.snapshots)
		check.mu.Unlock()
		if len(snapshots) != 1 || len(snapshots[0]) != 1 || snapshots[0][0].Project != "PV" {
			t.Fatalf("the done phase had snapshots %v, want one read of Dispatch's visibility", snapshots)
		}
		text := string(registry.Text(storeCheckOutcomeMetric))
		for _, want := range []string{
			`envoy_dispatch_event_store_check_outcome{phase="boot",copy="0",item="versions",state="unavailable"} 1`,
			`envoy_dispatch_event_store_check_outcome{phase="done",copy="0",item="visibility",state="unavailable"} 1`,
			`envoy_dispatch_event_store_check_outcome{phase="rewrite",copy="0",item="rewrite",state="pass"} 1`,
			`envoy_dispatch_event_store_check_outcome{phase="rewrite",copy="0",item="changes",state="missing"} 1`,
		} {
			if !strings.Contains(text, want+"\n") {
				t.Errorf("/metrics lacks %s:\n%s", want, text)
			}
		}
	})
}

// Every item of every phase reports missing until its phase runs, on each configured copy, and a
// between item on copy 0 alone only where one copy is configured.
func TestTheStoreCheckGaugesStartMissing(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	registerStoreCheckGauges(registry, 2)
	text := string(registry.Text(storeCheckOutcomeMetric))
	for _, want := range []string{
		`envoy_dispatch_event_store_check_outcome{phase="boot",copy="0",item="versions",state="missing"} 1`,
		`envoy_dispatch_event_store_check_outcome{phase="done",copy="1",item="visibility_between",state="missing"} 1`,
		`envoy_dispatch_event_store_check_outcome{phase="done",copy="1",item="visibility",state="pass"} 0`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("/metrics lacks %s:\n%s", want, text)
		}
	}
	if strings.Contains(text, `copy="0",item="visibility_between"`) {
		t.Errorf("copy 0 reports a between item beside a second copy:\n%s", text)
	}
	if control := string(registry.Text(storeCheckControlMetric)); !strings.Contains(control, `envoy_dispatch_event_store_check_control{phase="done"} 0`+"\n") {
		t.Errorf("the control is not 0 before the done phase:\n%s", control)
	}
	alone := metrics.New()
	registerStoreCheckGauges(alone, 1)
	if text := string(alone.Text(storeCheckOutcomeMetric)); !strings.Contains(text, `envoy_dispatch_event_store_check_outcome{phase="done",copy="0",item="versions_between",state="missing"} 1`+"\n") {
		t.Errorf("with one copy, copy 0 does not report the between items:\n%s", text)
	}
}

// The rewrite phase reads at most once a minute while the change is open, and stops at its bound.
func TestTheRewritePhaseReadsOnceAMinuteForAtMostItsBound(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		check := &hangingCheck{open: 1000}
		registry := metrics.New()
		run := newStoreCheckRun(check, registerStoreCheckGauges(registry, 1), nil, newStoreCheckSignals())
		run.rewriteFor = 10 * time.Minute
		began := time.Now()
		run.rewrite(t.Context())
		if took := time.Since(began); took > 10*time.Minute {
			t.Errorf("the rewrite phase ran %s, want at most its bound of 10 minutes", took)
		}
		if check.rewrites > 10 {
			t.Errorf("the rewrite phase read %d times in 10 minutes, want at most once a minute", check.rewrites)
		}
		if text := string(registry.Text(storeCheckOutcomeMetric)); !strings.Contains(text, `envoy_dispatch_event_store_check_outcome{phase="rewrite",copy="0",item="rewrite",state="unknown"} 1`+"\n") {
			t.Errorf("a rewrite still open at the bound is not unknown:\n%s", text)
		}
	})
}

// refusedRewrite answers its first rewrite reading open, and each later one refused with code 497,
// as where the server requires a grant for system tables and the schema login holds none.
type refusedRewrite struct {
	hangingCheck
}

func (r *refusedRewrite) Rewrite(context.Context, ...int) telemetry.CheckResult {
	r.note(telemetry.CheckPhaseRewrite)
	item := telemetry.CheckItem{State: telemetry.CheckUnknown, Code: 497, Differences: map[string]float64{}}
	if len(r.seen()) == 1 {
		item = telemetry.CheckItem{State: telemetry.CheckPartial, Coverage: 1, Differences: map[string]float64{"open": 1}}
	}
	return telemetry.CheckResult{Copies: []telemetry.CheckCopy{{Items: map[string]telemetry.CheckItem{telemetry.CheckRewrite: item}}}}
}

// A refused rewrite reading ends the rewrite phase: it is not sent again every minute for the rest
// of the hour, and /metrics keeps the last counts as stale with the refusal's code. Control: the
// first reading is open, so a phase that carried its open count forward would read again.
func TestARefusedRewriteReadingEndsTheRewritePhase(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		check := &refusedRewrite{}
		registry := metrics.New()
		run := newStoreCheckRun(check, registerStoreCheckGauges(registry, 1), nil, newStoreCheckSignals())
		run.rewrite(t.Context())
		if got := check.seen(); len(got) != 2 {
			t.Errorf("the rewrite phase read %d times, want twice: the open reading and the refused one", len(got))
		}
		text := string(registry.Text(storeCheckOutcomeMetric, storeCheckCodeMetric))
		for _, want := range []string{
			`envoy_dispatch_event_store_check_outcome{phase="rewrite",copy="0",item="rewrite",state="stale"} 1`,
			`envoy_dispatch_event_store_check_error_code{phase="rewrite",copy="0",item="rewrite"} 497`,
		} {
			if !strings.Contains(text, want+"\n") {
				t.Errorf("/metrics lacks %s:\n%s", want, text)
			}
		}
	})
}

// mixedCopies answers for two copies: copy 0's rewrite is open for its first three readings and
// then done; each reading of copy 1 is refused with code 497. It records which copies each reading
// asked for.
type mixedCopies struct {
	hangingCheck
	asked [][]int
}

func (m *mixedCopies) Rewrite(_ context.Context, copies ...int) telemetry.CheckResult {
	m.note(telemetry.CheckPhaseRewrite)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asked = append(m.asked, slices.Clone(copies))
	result := telemetry.CheckResult{Copies: make([]telemetry.CheckCopy, 2)}
	for ordinal := range 2 {
		if len(copies) > 0 && !slices.Contains(copies, ordinal) {
			continue
		}
		item := telemetry.CheckItem{State: telemetry.CheckUnknown, Code: 497, Differences: map[string]float64{}}
		if ordinal == 0 {
			item = telemetry.CheckItem{State: telemetry.CheckPass, Coverage: 1, Differences: map[string]float64{"open": 0}}
			if len(m.asked) <= 3 {
				item = telemetry.CheckItem{State: telemetry.CheckPartial, Coverage: 1, Differences: map[string]float64{"open": 1}}
			}
		}
		result.Copies[ordinal].Items = map[string]telemetry.CheckItem{telemetry.CheckRewrite: item}
	}
	return result
}

// Each copy ends its rewrite watching on its own: a copy whose read is refused is read once, while
// the phase keeps reading the other copy, whose rewrite is still open, once a minute until it is
// done. /metrics keeps the refused copy unknown with its code. Control: the open copy is read again.
func TestARefusedCopyIsNotReadAgainWhileAnotherCopyIsOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		check := &mixedCopies{}
		registry := metrics.New()
		run := newStoreCheckRun(check, registerStoreCheckGauges(registry, 2), nil, newStoreCheckSignals())
		run.rewrite(t.Context())
		check.mu.Lock()
		asked := slices.Clone(check.asked)
		check.mu.Unlock()
		if len(asked) != 4 {
			t.Fatalf("the rewrite phase read %d times (%v), want 4: three open readings of copy 0 and its done one", len(asked), asked)
		}
		if len(asked[0]) != 0 {
			t.Errorf("the first reading asked for copies %v, want every copy", asked[0])
		}
		for _, later := range asked[1:] {
			if !slices.Equal(later, []int{0}) {
				t.Errorf("a later reading asked for copies %v, want copy 0 alone: copy 1's read was refused", later)
			}
		}
		text := string(registry.Text(storeCheckOutcomeMetric, storeCheckCodeMetric))
		for _, want := range []string{
			`envoy_dispatch_event_store_check_outcome{phase="rewrite",copy="0",item="rewrite",state="pass"} 1`,
			`envoy_dispatch_event_store_check_outcome{phase="rewrite",copy="1",item="rewrite",state="unknown"} 1`,
			`envoy_dispatch_event_store_check_error_code{phase="rewrite",copy="1",item="rewrite"} 497`,
		} {
			if !strings.Contains(text, want+"\n") {
				t.Errorf("/metrics lacks %s:\n%s", want, text)
			}
		}
	})
}

// laggingCopy is a check whose done phase finds the copy's visibility a row short for its first
// lagging readings, as a copy a moment behind by replication does, and whole after them. Its other
// phases find nothing to report.
type laggingCopy struct {
	mu      sync.Mutex
	lagging int
	dones   int
}

func (l *laggingCopy) Boot(context.Context) telemetry.CheckResult {
	return telemetry.CheckResult{Copies: make([]telemetry.CheckCopy, 1)}
}

func (l *laggingCopy) Rewrite(context.Context, ...int) telemetry.CheckResult {
	return telemetry.CheckResult{Copies: make([]telemetry.CheckCopy, 1)}
}

func (l *laggingCopy) Done(context.Context, []telemetry.Visibility, error) telemetry.CheckResult {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dones++
	visibility := telemetry.CheckItem{State: telemetry.CheckPass, Coverage: 1, Differences: map[string]float64{"missing": 0}}
	if l.dones <= l.lagging {
		visibility = telemetry.CheckItem{State: telemetry.CheckFail, Coverage: 1, Differences: map[string]float64{"missing": 1}}
	}
	return telemetry.CheckResult{Copies: []telemetry.CheckCopy{{Items: map[string]telemetry.CheckItem{telemetry.CheckVisibility: visibility}}}, Control: true}
}

// The done phase reads again while an item shows a difference, each time with a new read of
// Dispatch's visibility, up to its bound, and publishes the last result: a copy that lacks a row at
// the first read and holds it at the second passes, and one that never gets it fails within the
// bound.
func TestTheDonePhaseReadsAgainWhileACopyCatchesUp(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		lagging int
		want    string
	}{
		{"a copy that holds the row at its second read passes", 1, telemetry.CheckPass},
		{"a copy that never gets the row fails", 1 << 20, telemetry.CheckFail},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				check := &laggingCopy{lagging: c.lagging}
				snapshots := 0
				read := func(context.Context) ([]telemetry.Visibility, error) {
					snapshots++
					return []telemetry.Visibility{{Project: "PV"}}, nil
				}
				signals := newStoreCheckSignals()
				signals.markMigrated()
				signals.markBooted()
				registry := metrics.New()
				run := newStoreCheckRun(check, registerStoreCheckGauges(registry, 1), read, signals)
				began := time.Now()
				run.run(t.Context())
				took := time.Since(began)
				switch {
				case c.lagging == 1 && check.dones != 2:
					t.Errorf("the done phase read %d times, want twice: once short of a row, once whole", check.dones)
				case check.dones < 2:
					t.Errorf("the done phase read %d times, want it to read again while the copy differs", check.dones)
				}
				if snapshots != check.dones {
					t.Errorf("the done phase read Dispatch's visibility %d times for %d readings, want a new read for each", snapshots, check.dones)
				}
				if took > 10*time.Minute {
					t.Errorf("the done phase ran %s, want it within its bound", took)
				}
				want := fmt.Sprintf(`envoy_dispatch_event_store_check_outcome{phase="done",copy="0",item="visibility",state="%s"} 1`, c.want)
				if text := string(registry.Text(storeCheckOutcomeMetric)); !strings.Contains(text, want+"\n") {
					t.Errorf("/metrics lacks %s:\n%s", want, text)
				}
			})
		})
	}
}

// lateRefusal answers for two copies: copy 0's rewrite stays open, and copy 1's is open at its first
// reading while each later reading of it is refused with code 497.
type lateRefusal struct {
	mu    sync.Mutex
	reads int
}

func (l *lateRefusal) Boot(context.Context) telemetry.CheckResult { return telemetry.CheckResult{} }

func (l *lateRefusal) Done(context.Context, []telemetry.Visibility, error) telemetry.CheckResult {
	return telemetry.CheckResult{}
}

func (l *lateRefusal) Rewrite(_ context.Context, copies ...int) telemetry.CheckResult {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reads++
	result := telemetry.CheckResult{Copies: make([]telemetry.CheckCopy, 2)}
	for ordinal := range 2 {
		if len(copies) > 0 && !slices.Contains(copies, ordinal) {
			continue
		}
		item := telemetry.CheckItem{State: telemetry.CheckPartial, Coverage: 1, Differences: map[string]float64{"open": 1}}
		if ordinal == 1 && l.reads > 1 {
			item = telemetry.CheckItem{State: telemetry.CheckUnknown, Code: 497, Differences: map[string]float64{}}
		}
		result.Copies[ordinal].Items = map[string]telemetry.CheckItem{telemetry.CheckRewrite: item}
	}
	return result
}

// At the rewrite phase's bound, a copy whose read was refused keeps its last counts as stale, and
// the phase writes into no result that /metrics may be reading: a scrape runs all through the
// phase, so under -race a write into a published map fails the test. Control: copy 0, still open
// at the bound, is unknown.
func TestARefusedCopyStaysStaleAtTheRewriteBound(t *testing.T) {
	t.Parallel()
	check := &lateRefusal{}
	registry := metrics.New()
	run := newStoreCheckRun(check, registerStoreCheckGauges(registry, 2), nil, newStoreCheckSignals())
	run.rewriteEvery, run.rewriteFor = time.Millisecond, 50*time.Millisecond
	stop := make(chan struct{})
	var scrapes sync.WaitGroup
	scrapes.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				registry.Text(storeCheckOutcomeMetric)
			}
		}
	})
	run.rewrite(t.Context())
	close(stop)
	scrapes.Wait()
	text := string(registry.Text(storeCheckOutcomeMetric, storeCheckCodeMetric))
	for _, want := range []string{
		`envoy_dispatch_event_store_check_outcome{phase="rewrite",copy="0",item="rewrite",state="unknown"} 1`,
		`envoy_dispatch_event_store_check_outcome{phase="rewrite",copy="1",item="rewrite",state="stale"} 1`,
		`envoy_dispatch_event_store_check_error_code{phase="rewrite",copy="1",item="rewrite"} 497`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("/metrics lacks %s:\n%s", want, text)
		}
	}
}

// boundAfterOneLook is a rewrite bound that passes right after the phase first asks whether it has:
// the first Err is nil and each later one is context.DeadlineExceeded. So the bound passes inside
// the first round, after the round has looked once, which a real timer can also do.
type boundAfterOneLook struct {
	context.Context
	mu    sync.Mutex
	looks int
}

func (b *boundAfterOneLook) Err() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.looks++
	if b.looks == 1 {
		return nil
	}
	return context.DeadlineExceeded
}

// A rewrite still open when the bound passes in the middle of a round ends unknown: the round looks
// at the bound once, so it does not publish the open reading as if there were time left and then
// stop because there is none. Control: the same phase with the bound not yet passed reads again.
func TestARewriteOpenWhenTheBoundPassesMidRoundIsUnknown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		passes    bool
		wantState string
		wantReads int
	}{
		{name: "the bound passes after the round's first look", passes: true, wantState: "unknown", wantReads: 2},
		{name: "control: the bound does not pass", passes: false, wantState: "pass", wantReads: 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			check := &hangingCheck{open: 2}
			registry := metrics.New()
			run := newStoreCheckRun(check, registerStoreCheckGauges(registry, 1), nil, newStoreCheckSignals())
			run.rewriteEvery, run.rewriteFor = time.Millisecond, time.Hour
			if c.passes {
				run.rewriteBound = func(ctx context.Context, _ time.Time) (context.Context, context.CancelFunc) {
					return &boundAfterOneLook{Context: ctx}, func() {}
				}
			}
			run.rewrite(t.Context())
			text := string(registry.Text(storeCheckOutcomeMetric))
			want := fmt.Sprintf(`envoy_dispatch_event_store_check_outcome{phase="rewrite",copy="0",item="rewrite",state=%q} 1`, c.wantState)
			if !strings.Contains(text, want+"\n") {
				t.Errorf("/metrics lacks %s:\n%s", want, text)
			}
			if got := check.rewrites; got != c.wantReads {
				t.Errorf("the phase read the rewrite %d times, want %d", got, c.wantReads)
			}
		})
	}
}
