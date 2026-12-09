//go:build e2e

// The admission-pass load rig's driver: one test per mode, each run once per arm by
// scripts/e2e/admission-pass-load.sh with that arm's `legion` (scripts/e2e/docs/admission-pass-load.md
// says what each mode drives and how its log is read). Each mode boots the arm's daemon over the
// rig (admission_load_rig_live_test.go), drives it, and writes a report of what it read into the
// arm's output; TestAdmissionPassLoadJudge reads both arms' reports and prints one
// `RESULT <check> <arm> pass|fail|not-run <reason>` line for each check and arm, and the VERDICT.
//
// The modes:
//
//   - TestAdmissionPassLoadSmoke, both arms at a small seed: every part of the rig once, the
//     owed pass's planted failure and its retry, a few completions, a short load, and the daemon's
//     account of a consumer whose nats-server stopped.
//   - TestAdmissionPassLoadCalibration, the base arm at the c-keeps-up load for 5 minutes at one
//     round-trip delay: the median handler stage of the record-writing Dispatch facts.
//   - TestAdmissionPassLoadCoalesce (c-coalesce): 50 Dispatch issue events in 2 s, the listed
//     facts, then 10 minutes of Dispatch events at 1/s.
//   - TestAdmissionPassLoadSameDecisions (c-same-decisions): the scripted steps, each settled for
//     15 s, and the dump after each.
//   - TestAdmissionPassLoadKeepsUp (c-keeps-up): 30 minutes at R3's rates with 20 completions.

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The pass lines' fact names of the kinds the rig drives (admit's PassReport.Fact, the fact's Go
// type).
var (
	loadOwedFact     = fmt.Sprintf("%T", intake.OwedPass{})
	loadDispatchFact = fmt.Sprintf("%T", intake.DispatchIssue{})
)

// loadListedFacts is each listed fact c-coalesce drives, in its order, by its pass line's fact.
var loadListedFacts = []string{
	fmt.Sprintf("%T", intake.P0BoundChanged{}), fmt.Sprintf("%T", intake.ControllerTick{}), loadDispatchFact,
	fmt.Sprintf("%T", intake.ProjectUpdated{}), fmt.Sprintf("%T", intake.DaemonBooted{}),
	fmt.Sprintf("%T", intake.RankDecisionRead{}), fmt.Sprintf("%T", intake.DispatchConsumerPosition{}),
}

// loadSettle is how long each step of c-same-decisions settles: at least the rest, one pass, one
// rank read and its pass at INFRA's size.
const loadSettle = 15 * time.Second

// loadRun is what every mode's report starts with: the arm, its binary, the round-trip delay, the
// seed, and the boots, launches and rank fallbacks of the run, with the rates its publishers
// reached over its load window.
type loadRun struct {
	Arm           string            `json:"arm"`
	Legion        string            `json:"legion"`
	DelayMs       int64             `json:"delayMs"`
	Scale         float64           `json:"scale"`
	Shape         map[string]int    `json:"shape"`
	Boots         int               `json:"boots"`
	Launched      int               `json:"launched"`
	RankFallbacks int               `json:"rankFallbacks"`
	Rates         []loadRateReading `json:"rates,omitempty"`
	Started       time.Time         `json:"started"`
	Ended         time.Time         `json:"ended"`
	SchemaVersion []int64           `json:"schemaVersions"`
	LiveReads     loadStatementSum  `json:"liveReads"`
	StageLines    int               `json:"stageLines"`
	RefreshLines  int               `json:"refreshLines"`
	// BootFree is the free slots the state route showed at the first boot's settle, which the
	// seed's free must equal (freeAtBoot).
	BootFree int `json:"bootFree"`
}

// loadStatementSum is the live records read's counter over the run.
type loadStatementSum struct {
	Calls   int64   `json:"calls"`
	TotalMs float64 `json:"totalMs"`
}

// newRun starts the mode's run: the inputs, the rig over shape and its first boot.
func newRun(t *testing.T, shape func(scale float64) loadShape) (*loadRig, *loadRun) {
	t.Helper()
	in := loadInputsOf(t)
	s := shape(in.scale)
	r := startLoadRig(t, in, s)
	run := &loadRun{Arm: in.arm, Legion: in.legion, DelayMs: in.delay.Milliseconds(), Scale: in.scale, Started: time.Now(),
		Shape: map[string]int{"live": s.live, "line": s.line, "holders": s.holders, "p0Holders": s.p0Holders, "cap": s.cap, "free": s.free,
			"completions": s.completions, "reviewers": s.reviewers}}
	r.resetStatements()
	r.step("boot", func() {
		r.boot()
		r.settleBoot()
		run.BootFree = r.freeAtBoot()
	})
	return r, run
}

// settleBoot waits for the boot's own work to end: every consumer made, the Dispatch consumer
// holding nothing back, and the boot's rank read answered (no rank still asked for), within 15
// minutes.
func (r *loadRig) settleBoot() {
	started := time.Now()
	settled := testwait.Holds(15*time.Minute, time.Second, func() bool {
		for _, reading := range r.readConsumers() {
			if reading.Error != "" || reading.Pending > 0 {
				return false
			}
		}
		return true
	})
	r.note("the boot settled in %s (consumers caught up: %t)", time.Since(started).Round(time.Second), settled)
}

// freeAtBoot is the free slots the state route shows once the first boot's own passes have run
// (one settle after the consumers caught up): its admission block's cap, less the slots in use,
// plus the P0 slots, which start outside the cap. Only the roots a step mints may take a free
// slot, since every root of the seeded line waits on a blocker, so the count must be the seed's
// free on both arms; a run where it is not fails, naming the count.
func (r *loadRig) freeAtBoot() int {
	time.Sleep(loadSettle)
	var state struct {
		Admission struct {
			Slots *struct {
				InUse int `json:"inUse"`
				Cap   int `json:"cap"`
				P0    int `json:"p0"`
			} `json:"slots"`
		} `json:"admission"`
	}
	if err := json.Unmarshal(r.state(), &state); err != nil {
		r.t.Fatalf("decode the state route: %v", err)
	}
	slots := state.Admission.Slots
	if slots == nil {
		r.t.Fatal("the state route names no admission.slots, so the free slots at the boot cannot be read")
	}
	free := slots.Cap - slots.InUse + slots.P0
	r.note("at the boot's settle %d slot(s) stand free (cap %d, %d in use, %d P0); the seed holds %d free", free, slots.Cap, slots.InUse,
		slots.P0, r.seed.shape.free)
	if free != r.seed.shape.free {
		r.t.Fatalf("at the boot's settle %d slot(s) stand free, want the seed's %d: a root of the blocked line took a slot, or a seeded holder gave one back",
			free, r.seed.shape.free)
	}
	return free
}

// finish writes the run's common readings onto run at the run's end.
func (r *loadRig) finish(run *loadRun) {
	r.stop()
	log := r.readLog()
	run.Ended, run.Boots, run.Launched, run.RankFallbacks = time.Now(), r.boots, r.launched(), log.RankFallbacks
	run.StageLines, run.RefreshLines = len(log.Stages), len(log.Refreshes)
	calls, total := r.liveIssueCalls()
	run.LiveReads = loadStatementSum{Calls: calls, TotalMs: float64(total) / float64(time.Millisecond)}
	rows, err := r.pool.Query(r.t.Context(), "select version::bigint from schema_version order by version")
	if err != nil {
		r.t.Fatalf("read schema_version: %v", err)
	}
	for rows.Next() {
		var version int64
		if err := rows.Scan(&version); err != nil {
			r.t.Fatal(err)
		}
		run.SchemaVersion = append(run.SchemaVersion, version)
	}
	rows.Close()
	r.copyStandinLog()
}

// ---- the burst and the listed facts -------------------------------------------------------------

// loadBurst is a burst of Dispatch issue events: each event's id and its class, when the first was
// published, when the last was applied, and the live records read's counter around it.
type loadBurst struct {
	Events       []loadBurstEvent      `json:"events"`
	FirstPublish time.Time             `json:"firstPublish"`
	LastPublish  time.Time             `json:"lastPublish"`
	LastApplied  time.Time             `json:"lastApplied"`
	Samples      []loadStatementSample `json:"samples"`
}

// loadBurstEvent is one event of a burst.
type loadBurstEvent struct {
	ID    string    `json:"id"`
	Key   string    `json:"key"`
	Class loadClass `json:"class"`
}

// burst publishes counts[class] events of each class within spread, sampling the live records
// read's counter every 100 ms from before the first publish to after the last event's commit.
func (r *loadRig) burst(counts map[loadClass]int, spread time.Duration) loadBurst {
	var order []loadClass
	for _, class := range []loadClass{classLine, classHolder, classOther, classOutOfTodo, classTodoUnlabelled, classNewRoot} {
		for range counts[class] {
			order = append(order, class)
		}
	}
	r.rng.Shuffle(len(order), func(a, b int) { order[a], order[b] = order[b], order[a] })
	used := map[string]bool{}
	ctx, cancel := context.WithCancel(r.t.Context())
	samples := r.sampleStatements(ctx, 100*time.Millisecond)
	time.Sleep(250 * time.Millisecond)
	b := loadBurst{FirstPublish: time.Now()}
	gap := spread / time.Duration(max(1, len(order)))
	for n, class := range order {
		issue := r.drawIssue(class)
		for used[issue.key] {
			issue = r.drawIssue(class)
		}
		used[issue.key] = true
		time.Sleep(time.Until(b.FirstPublish.Add(time.Duration(n) * gap)))
		b.Events = append(b.Events, loadBurstEvent{ID: r.publishIssue(issue), Key: issue.key, Class: class})
	}
	b.LastPublish = time.Now()
	ids := make([]string, len(b.Events))
	for n, e := range b.Events {
		ids[n] = e.ID
	}
	b.LastApplied = r.awaitProcessed("dispatch", 10*time.Minute, ids...)
	time.Sleep(250 * time.Millisecond)
	cancel()
	b.Samples = samples()
	r.note("published %d Dispatch issue events in %s; the last was applied %s after the first publish", len(b.Events),
		b.LastPublish.Sub(b.FirstPublish).Round(time.Millisecond), b.LastApplied.Sub(b.FirstPublish).Round(time.Millisecond))
	return b
}

// loadListed is one listed fact the rig drove: its fact, when it was driven, the processed event
// it applied as where it has one, and the pass lines of its fact that began after it was driven.
type loadListed struct {
	Fact      string     `json:"fact"`
	Driven    time.Time  `json:"driven"`
	EventID   string     `json:"eventId,omitempty"`
	Processed time.Time  `json:"processed,omitzero"`
	Passes    []loadPass `json:"passes"`
}

// awaitPass waits up to bound for a pass line of fact, not owed, that began at or after since,
// and answers the pass lines of that fact since then. A base daemon writes none, so it waits the
// bound out.
func (r *loadRig) awaitPass(fact string, since time.Time, bound time.Duration) []loadPass {
	log, _ := r.awaitLog(bound, func(log loadLog) bool {
		for _, p := range passesSince(log, since) {
			if p.Fact == fact && !p.Owed {
				return true
			}
		}
		return false
	})
	var found []loadPass
	for _, p := range passesSince(log, since) {
		if p.Fact == fact {
			found = append(found, p)
		}
	}
	return found
}

// passBound is how long a step waits for a listed fact's pass line: on the base, which writes
// none, a settle; on the head, up to a minute.
func (r *loadRig) passBound() time.Duration {
	if r.in.arm == "base" {
		return 10 * time.Second
	}
	return time.Minute
}

// driveListed drives c-coalesce's listed facts in their order (loadListedFacts): the operator's P0
// bound set to the P0 holders seeded, the controller's next tick, the first unblocked root of the
// line (firstWaiting) moved under a running tree, Dispatch's project.updated, a restart with a new
// root published while the daemon is down, so the boot's catch-up holds it until the consumer reads
// the stream, the rank read the boot asks for, and the Dispatch consumer position that releases
// the hold.
func (r *loadRig) driveListed() []loadListed {
	var listed []loadListed
	record := func(fact, eventID string, driven time.Time, bound time.Duration) {
		l := loadListed{Fact: fact, Driven: driven, EventID: eventID}
		if r.in.arm == "base" && fact != loadListedFacts[1] {
			// The base writes no pass line: its wait is a settle, but for the tick, which the
			// controller's 30-second wake makes, so both arms see one before the next fact.
			bound = min(bound, 10*time.Second)
		}
		l.Passes = r.awaitPass(fact, driven, bound)
		if eventID != "" {
			l.Processed, _ = r.processedAt("dispatch", eventID)
		}
		r.note("%s driven at %s: %d pass line(s) of it since", fact, driven.Format(time.RFC3339Nano), len(l.Passes))
		listed = append(listed, l)
	}
	driven := time.Now()
	r.setP0Bound(r.seed.shape.p0Holders)
	record(loadListedFacts[0], "", driven, r.passBound())

	driven = time.Now()
	record(loadListedFacts[1], "", driven, 45*time.Second)

	moved := r.issue(r.firstWaiting())
	tree := r.seed.byKey[r.seed.holders[len(r.seed.holders)-1]]
	moved.parent = tree.key
	driven = time.Now()
	id := r.publishIssue(moved)
	r.awaitProcessed("dispatch", 2*time.Minute, id)
	record(loadListedFacts[2], id, driven, r.passBound())

	driven = time.Now()
	project := r.publishProjectUpdated(2)
	r.awaitProcessed("dispatch", 2*time.Minute, project)
	record(loadListedFacts[3], project, driven, r.passBound())

	// The held root is a root the step mints while the daemon is down, so no blocker holds it.
	held := r.seed.newRoot(false)
	r.stop()
	behind := r.publishIssue(held)
	driven = time.Now()
	r.boot()
	record(loadListedFacts[4], "", driven, 3*time.Minute)
	record(loadListedFacts[5], "", driven, 3*time.Minute)
	r.awaitProcessed("dispatch", 5*time.Minute, behind)
	record(loadListedFacts[6], behind, driven, 3*time.Minute)
	return listed
}

// ---- the smoke ----------------------------------------------------------------------------------

// loadSmokeReport is what the smoke read of one arm.
type loadSmokeReport struct {
	loadRun
	Burst           loadBurst               `json:"burst"`
	Listed          []loadListed            `json:"listed"`
	Failure         loadPlantedFailure      `json:"plantedFailure"`
	Completions     []loadCompletionTiming  `json:"completions"`
	Consumers       [][]loadConsumerReading `json:"consumers"`
	Dump            loadDump                `json:"dump"`
	Unavailable     json.RawMessage         `json:"unavailable,omitempty"`
	Passes          map[string]int          `json:"passes"`
	OwedPasses      int                     `json:"owedPasses"`
	OwedFailures    []loadOwedFailure       `json:"owedFailures"`
	CompletionLines []loadCompletion        `json:"completionLines"`
}

// loadPlantedFailure is the planted failure of a pass: the owing event, the backends ended, the
// failure lines the head wrote, the first owed pass after the failure, and whether the event was
// applied in the end.
type loadPlantedFailure struct {
	EventID   string            `json:"eventId"`
	Published time.Time         `json:"published"`
	Ended     int               `json:"backendsEnded"`
	Failures  []loadOwedFailure `json:"failures"`
	Retry     *loadPass         `json:"retry,omitempty"`
	Applied   bool              `json:"applied"`
	Rest      float64           `json:"restSeconds"`
}

// TestAdmissionPassLoadSmoke runs every part of the rig once on a small seed.
func TestAdmissionPassLoadSmoke(t *testing.T) {
	// Not parallel: it owns the one PostgreSQL, nats-server and tmux server the script started for this arm.
	r, run := newRun(t, func(scale float64) loadShape { return infraShape(scale, 1) })
	report := loadSmokeReport{}
	mix := loadMixOf(t)
	r.step("burst", func() {
		report.Burst = r.burst(map[loadClass]int{classLine: 2, classHolder: 2, classOther: 1, classOutOfTodo: 1, classTodoUnlabelled: 2, classNewRoot: 2}, 2*time.Second)
	})
	r.step("listed-facts", func() { report.Listed = r.driveListed() })
	r.step("planted-failure", func() { report.Failure = r.plantFailure() })
	r.step("load", func() {
		window := r.in.windowOr(2 * time.Minute)
		var roots []*loadIssue
		for _, key := range r.seed.completions {
			roots = append(roots, r.seed.byKey[key])
		}
		r.resetRates()
		report.Completions = r.load(window, mix, roots, 30*time.Second, func() { report.Consumers = append(report.Consumers, r.readConsumers()) })
		run.Rates = r.rates(window)
	})
	r.step("dump", func() {
		time.Sleep(loadSettle)
		report.Dump = r.dump(0)
	})
	r.step("consumer-unavailable", func() { report.Unavailable = r.readUnavailable() })
	log := r.readLog()
	report.Passes = map[string]int{}
	for _, p := range log.Passes {
		report.Passes[p.Fact]++
		if p.Owed {
			report.OwedPasses++
		}
	}
	report.OwedFailures, report.CompletionLines = log.OwedFailures, log.Completions
	r.finish(run)
	report.loadRun = *run
	r.writeReport("smoke", report)
}

// plantFailure plants a failure of the pass a recorded slot holder's event owes, as c-same-decisions
// adds it. The live records read of a small project ends in a millisecond, too soon to be caught,
// so the driver holds the slots table locked while it plants the failure: every read of the live
// records waits on the lock, running, and the driver ends the backend that runs one
// (pg_terminate_backend), as a database failure ends a pass.
//
// On the head the event owes its pass, which the timer runs after the rest from the last pass: so
// the driver first has another holder's event owe a pass and waits for that pass, then publishes
// the event, waits for its commit and locks inside the rest, and ends each backend running the read
// until the owed pass logs its failure (at most 30 s). On the base the event runs its own pass in
// its own transaction: the driver locks before the event and ends the backend running that read,
// ending the transaction and its pass. Then it lets the lock go and waits for the event's retry.
func (r *loadRig) plantFailure() loadPlantedFailure {
	holder := r.seed.byKey[r.seed.holders[len(r.seed.holders)/2]]
	failure := loadPlantedFailure{}
	before := len(r.readLog().OwedFailures)
	// Both arms take the same events: the priming event before the failing one.
	prime := r.seed.byKey[r.seed.holders[len(r.seed.holders)/2+1]]
	since := time.Now()
	r.publishIssue(prime)
	if r.in.arm == "base" {
		time.Sleep(3 * time.Second)
		release := r.lockSlots()
		failure.Published = time.Now()
		failure.EventID = r.publishIssue(holder)
		failure.Ended = r.terminatePasses(5*time.Second, func(ended int) bool { return ended > 0 })
		release()
	} else {
		r.awaitLog(time.Minute, func(log loadLog) bool { return countOwed(log.Passes, since, time.Now().Add(time.Hour)) > 0 })
		failure.Published = time.Now()
		failure.EventID = r.publishIssue(holder)
		r.awaitProcessed("dispatch", 2*time.Minute, failure.EventID)
		release := r.lockSlots()
		failure.Ended = r.terminatePasses(30*time.Second, func(int) bool { return len(r.readLog().OwedFailures) > before })
		release()
	}
	log, _ := r.awaitLog(time.Minute, func(log loadLog) bool {
		if r.in.arm == "base" {
			_, applied := r.processedAt("dispatch", failure.EventID)
			return applied
		}
		failed := log.OwedFailures[before:]
		if len(failed) == 0 {
			return false
		}
		for _, p := range passesSince(log, failed[0].At) {
			if p.Owed {
				return true
			}
		}
		return false
	})
	_, failure.Applied = r.processedAt("dispatch", failure.EventID)
	failure.Failures = log.OwedFailures[before:]
	if len(failure.Failures) > 0 {
		for _, p := range passesSince(log, failure.Failures[len(failure.Failures)-1].At) {
			if p.Owed {
				pass := p
				failure.Retry = &pass
				failure.Rest = p.Began.Sub(failure.Failures[len(failure.Failures)-1].At).Seconds()
				break
			}
		}
	}
	r.note("planted failure: %d backend(s) ended, %d failure line(s), retried %t, the event applied %t", failure.Ended, len(failure.Failures),
		failure.Retry != nil, failure.Applied)
	return failure
}

// readUnavailable stops the arm's nats-server and reads the daemon's state route until a consumer
// names what NATS did not answer (api.ConsumerLagView's Unavailable), within 2 minutes, and keeps
// that reading's consumers.
func (r *loadRig) readUnavailable() json.RawMessage {
	if !r.stopNATS() {
		r.note("the nats-server was not stopped (%s names none, or it did not end)", loadNATSPIDEnv)
		return nil
	}
	var found []byte
	testwait.Holds(2*time.Minute, time.Second, func() bool {
		consumers, err := readLoadConsumers(r.state())
		if err != nil {
			return false
		}
		for _, c := range consumers {
			if c.Unavailable != "" {
				found, _ = json.MarshalIndent(consumers, "", "  ")
				return true
			}
		}
		return false
	})
	if found != nil {
		_ = os.WriteFile(filepath.Join(r.in.out, "unavailable-consumers.json"), append(found, '\n'), 0o644)
		r.note("the state route read a consumer as unavailable at %s", time.Now().UTC().Format(time.RFC3339))
	}
	return found
}

// ---- calibration --------------------------------------------------------------------------------

// loadCalibrationReport is the median stage times of the record-writing Dispatch facts at one
// delay.
type loadCalibrationReport struct {
	loadRun
	Window         float64 `json:"windowSeconds"`
	Facts          int     `json:"facts"`
	MedianHandler  float64 `json:"medianHandlerSeconds"`
	MedianLockWait float64 `json:"medianLockWaitSeconds"`
	MedianTotal    float64 `json:"medianTotalSeconds"`
}

// TestAdmissionPassLoadCalibration runs the base arm at the c-keeps-up load for 5 minutes and
// reads the median handler stage of its record-writing Dispatch facts from the stage sample.
func TestAdmissionPassLoadCalibration(t *testing.T) {
	// Not parallel: it owns the one PostgreSQL, nats-server and tmux server the script started for this arm.
	r, run := newRun(t, func(scale float64) loadShape { return infraShape(scale, 0) })
	mix := loadMixOf(t)
	report := loadCalibrationReport{}
	r.step("load", func() {
		window := r.in.windowOr(5 * time.Minute)
		report.Window = window.Seconds()
		var roots []*loadIssue
		for _, key := range r.seed.completions {
			roots = append(roots, r.seed.byKey[key])
		}
		r.resetRates()
		r.load(window, mix, roots, time.Minute, func() { r.readConsumers() })
		run.Rates = r.rates(window)
	})
	stages := dispatchStages(r.readLog(), nil)
	report.Facts = len(stages)
	report.MedianHandler = medianOf(stages, func(s loadStage) time.Duration { return s.Handler })
	report.MedianLockWait = medianOf(stages, func(s loadStage) time.Duration { return s.LockWait })
	report.MedianTotal = medianOf(stages, func(s loadStage) time.Duration { return s.Total })
	r.note("delay %s: %d record-writing Dispatch facts sampled, median handler %.3fs", r.in.delay, report.Facts, report.MedianHandler)
	r.finish(run)
	report.loadRun = *run
	r.writeReport("calibration", report)
}

// dispatchStages is the stage sample's lines of applied Dispatch issue facts, those whose event
// key keys names where keys is not nil.
func dispatchStages(log loadLog, keys map[string]bool) []loadStage {
	var found []loadStage
	for _, s := range log.Stages {
		if s.Consumer == loadConsumers[0] && s.Fact == loadDispatchFact && s.Outcome == "applied" && (keys == nil || keys[s.EventKey]) {
			found = append(found, s)
		}
	}
	return found
}

// medianOf is the median of of's durations over items, in seconds, 0 for none.
func medianOf[T any](items []T, of func(T) time.Duration) float64 {
	if len(items) == 0 {
		return 0
	}
	values := make([]float64, len(items))
	for n, item := range items {
		values[n] = of(item).Seconds()
	}
	sort.Float64s(values)
	if len(values)%2 == 1 {
		return values[len(values)/2]
	}
	return (values[len(values)/2-1] + values[len(values)/2]) / 2
}

// ---- c-coalesce ---------------------------------------------------------------------------------

// loadCoalesceReport is what c-coalesce's run read of one arm.
type loadCoalesceReport struct {
	loadRun
	Burst        loadBurst    `json:"burst"`
	BurstHandler []float64    `json:"burstHandlerSeconds"`
	Listed       []loadListed `json:"listed"`
	SeriesStart  time.Time    `json:"seriesStart"`
	SeriesEnd    time.Time    `json:"seriesEnd"`
	Passes       []loadPass   `json:"passes"`
}

// TestAdmissionPassLoadCoalesce drives c-coalesce: the burst of 50 events across every branch of
// the Dispatch path (15 roots of the line, 15 slot holders, 5 unrecorded issues out of todo, 10
// unrecorded unlabelled issues in todo with a slot free, 5 new labelled roots), the listed facts in
// their order, and 10 minutes of Dispatch events at 1/s by the mix's class shares.
func TestAdmissionPassLoadCoalesce(t *testing.T) {
	// Not parallel: it owns the one PostgreSQL, nats-server and tmux server the script started for this arm.
	r, run := newRun(t, func(scale float64) loadShape { return infraShape(scale, 1) })
	mix := loadMixOf(t)
	report := loadCoalesceReport{}
	r.step("burst", func() {
		report.Burst = r.burst(map[loadClass]int{classLine: 15, classHolder: 15, classOutOfTodo: 5, classTodoUnlabelled: 10, classNewRoot: 5}, 2*time.Second)
	})
	r.step("settle", func() { time.Sleep(loadSettle) })
	r.step("listed-facts", func() { report.Listed = r.driveListed() })
	r.step("series", func() {
		window := r.in.windowOr(10 * time.Minute)
		r.resetRates()
		report.SeriesStart = time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), window)
		pace(ctx, loadDispatchRate, func(int) { r.publishIssue(r.drawIssue(r.drawClass(mix))) })
		cancel()
		report.SeriesEnd = time.Now()
		run.Rates = r.rates(window)[:1]
		time.Sleep(loadSettle)
	})
	log := r.readLog()
	report.Passes = log.Passes
	keys := map[string]bool{}
	for _, e := range report.Burst.Events {
		keys[stageKey(e.ID)] = true
	}
	for _, s := range dispatchStages(log, keys) {
		report.BurstHandler = append(report.BurstHandler, s.Handler.Seconds())
	}
	r.finish(run)
	report.loadRun = *run
	r.writeReport("c-coalesce", report)
}

// ---- c-same-decisions ---------------------------------------------------------------------------

// loadDump is the state c-same-decisions compares after a step: every issue's key, phase, status,
// tree, whether it holds a slot, its hold and its awaiting kind; the admission block of the state
// route with its times removed and its lists sorted; and the set of controller notices the daemon
// published to Envoy during the step (kind and issue).
type loadDump struct {
	Issues    []string        `json:"issues"`
	Admission json.RawMessage `json:"admission"`
	Notices   []string        `json:"notices"`
}

// loadStepReport is one step of c-same-decisions.
type loadStepReport struct {
	Name  string    `json:"name"`
	Began time.Time `json:"began"`
	Dump  loadDump  `json:"dump"`
	Note  string    `json:"note,omitempty"`
}

// loadSameDecisionsReport is what c-same-decisions read of one arm.
type loadSameDecisionsReport struct {
	loadRun
	Steps   []loadStepReport   `json:"steps"`
	Failure loadPlantedFailure `json:"plantedFailure"`
	Restart loadRestartReading `json:"restart"`
	Passes  []loadPass         `json:"passes"`
}

// loadRestartReading is the restart while a pass is owed: the root the pass owed, whether the
// head's log shows the pass still owed at the stop (no pass line from the owing event's commit to
// the stop), and the pass line that admitted the root after the boot.
type loadRestartReading struct {
	Root       string    `json:"root"`
	Released   string    `json:"released"`
	Committed  time.Time `json:"committed"`
	Stopped    time.Time `json:"stopped"`
	OwedAtStop bool      `json:"owedAtStop"`
	Admitted   bool      `json:"admitted"`
	AdmittedBy *loadPass `json:"admittedBy,omitempty"`
}

// TestAdmissionPassLoadSameDecisions drives c-same-decisions' steps one at a time, each settled
// for 15 s and dumped: roots up to and above the cap, a P0 root at the bound, a catch-up hold and
// its release, a slot released, a queued root moved under a live tree and back 200 ms later, the
// planted failure of a pass, and a stop while a pass is owed, booted again with nothing published.
func TestAdmissionPassLoadSameDecisions(t *testing.T) {
	// Not parallel: it owns the one PostgreSQL, nats-server and tmux server the script started for this arm.
	r, run := newRun(t, func(scale float64) loadShape { return infraShape(scale, 2) })
	report := loadSameDecisionsReport{}
	step := func(name string, drive func() string) {
		r.step(name, func() {
			began := time.Now()
			sent := len(r.notices.allAccepted())
			note := drive()
			time.Sleep(loadSettle)
			report.Steps = append(report.Steps, loadStepReport{Name: name, Began: began, Dump: r.dump(sent), Note: note})
		})
	}
	root := func(p0 bool) string {
		i := r.seed.newRoot(p0)
		r.placeOnBoard(i)
		id := r.publishIssue(i)
		r.awaitProcessed("dispatch", 2*time.Minute, id)
		return i.key
	}
	step("a-root-under-the-cap", func() string { return root(false) })
	step("a-root-at-the-cap", func() string { return root(false) })
	step("a-root-above-the-cap", func() string { return root(false) })
	step("a-p0-root-at-the-bound", func() string {
		r.setP0Bound(r.seed.shape.p0Holders)
		return root(true)
	})
	step("a-catch-up-hold-and-its-release", func() string {
		held := r.seed.newRoot(false)
		r.stop()
		id := r.publishIssue(held)
		r.boot()
		r.awaitProcessed("dispatch", 5*time.Minute, id)
		return held.key
	})
	step("a-slot-released", func() string {
		holder := r.nonP0Holder(0)
		holder.status = "done"
		id := r.publishIssue(holder)
		r.awaitProcessed("dispatch", 2*time.Minute, id)
		return holder.key
	})
	step("a-queued-root-moved-under-a-live-tree-and-back", func() string {
		moved := r.issue(r.firstWaiting())
		tree := r.nonP0Holder(1)
		moved.parent = tree.key
		there := r.publishIssue(moved)
		time.Sleep(200 * time.Millisecond)
		moved.parent = ""
		back := r.publishIssue(moved)
		r.awaitProcessed("dispatch", 2*time.Minute, there, back)
		return moved.key + " under " + tree.key + " and back"
	})
	step("a-planted-failure", func() string {
		report.Failure = r.plantFailure()
		return report.Failure.EventID
	})
	step("a-restart-with-a-pass-owed", func() string {
		report.Restart = r.restartOwed()
		return report.Restart.Root
	})
	report.Passes = r.readLog().Passes
	r.finish(run)
	report.loadRun = *run
	r.writeReport("c-same-decisions", report)
}

// nonP0Holder is the n-th slot holder that is neither P0 nor a completion root nor in reviewing.
func (r *loadRig) nonP0Holder(n int) *loadIssue {
	for _, key := range r.seed.holders {
		i := r.seed.byKey[key]
		if !i.p0 && !i.completion && i.class == classHolder && i.status != "done" && !slices.Contains(r.seed.reviewers, key) {
			if n == 0 {
				return i
			}
			n--
		}
	}
	r.t.Fatal("the seed holds too few non-P0 slot holders")
	return nil
}

// restartOwed stops the daemon while a pass is owed and boots it again: it waits for an owed pass
// (the head) or a settle (the base) so the next owe falls inside the rest, then publishes a slot
// holder's move to done, which releases its slot in the pass it owes and lets the first root of the
// line in, waits for the event's commit, and stops the daemon at once. After the boot it publishes
// nothing, and reads whether the root was admitted and, on the head, by which pass.
func (r *loadRig) restartOwed() loadRestartReading {
	// Queue an unblocked non-P0 root for the slot this step releases. If the preceding parent
	// move left capacity, fill it one root per settle first, so stopping with debt cannot merely
	// find the target already admitted. At most cap holders can take slots before one waits.
	for n := 0; n <= r.seed.shape.cap; n++ {
		root := r.seed.newRoot(false)
		r.awaitProcessed("dispatch", 2*time.Minute, r.publishIssue(root))
		time.Sleep(loadSettle)
		if !r.slotted(root.key) {
			break
		}
		if n == r.seed.shape.cap {
			r.t.Fatal("no scripted root waits after filling the cap one root per settle")
		}
	}
	holder := r.nonP0Holder(0)
	waiting := r.firstWaiting()
	reading := loadRestartReading{Root: waiting, Released: holder.key}
	prime := r.nonP0Holder(1)
	since := time.Now()
	r.publishIssue(prime)
	if r.in.arm == "head" {
		r.awaitLog(time.Minute, func(log loadLog) bool {
			for _, p := range passesSince(log, since) {
				if p.Owed {
					return true
				}
			}
			return false
		})
	} else {
		time.Sleep(3 * time.Second)
	}
	holder.status = "done"
	id := r.publishIssue(holder)
	for {
		if at, ok := r.processedAt("dispatch", id); ok {
			reading.Committed = at
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.stop()
	reading.Stopped = time.Now()
	log := r.readLog()
	reading.OwedAtStop = r.in.arm == "head" && len(passesSince(log, reading.Committed)) == 0
	r.boot()
	booted := time.Now()
	reading.Admitted = testwait.Holds(2*time.Minute, 250*time.Millisecond, func() bool { return r.slotted(waiting) })
	for _, p := range passesSince(r.readLog(), booted.Add(-time.Minute)) {
		if p.Admitted > 0 && p.Began.After(reading.Stopped) {
			pass := p
			reading.AdmittedBy = &pass
			break
		}
	}
	r.note("restart with a pass owed (%t at the stop): %s admitted %t", reading.OwedAtStop, waiting, reading.Admitted)
	return reading
}

// firstWaiting is the first non-P0 root of the admission line, as the state route shows it, that
// waits on no blocker: a root a step minted, never a root of the seeded line. A P0 root held at
// its bound cannot use the non-P0 slot the restart step releases.
func (r *loadRig) firstWaiting() string {
	var state struct {
		Admission struct {
			Waiting []string `json:"waiting"`
		} `json:"admission"`
	}
	if err := json.Unmarshal(r.state(), &state); err != nil {
		r.t.Fatal(err)
	}
	for _, key := range state.Admission.Waiting {
		if i := r.issue(key); i != nil && !i.p0 && len(i.blockers) == 0 {
			return key
		}
	}
	r.t.Fatalf("no unblocked non-P0 scripted root waits in the line (%d issues wait)", len(state.Admission.Waiting))
	return ""
}

// dump is the step's dump (loadDump), the notices those published since the sent-th.
func (r *loadRig) dump(sent int) loadDump {
	var d loadDump
	rows, err := r.pool.Query(r.t.Context(), `select i.key, i.phase, i.status, i.tree,
		exists(select 1 from slots s where s.issue = i.key),
		coalesce(i.hold_reason, ''), coalesce(i.held_from, ''),
		case when i.awaiting_ask is not null then 'ask' when i.awaiting_gate_version is not null then 'gate' else '' end
		from issues i where i.project = $1 order by i.key`, loadProject)
	if err != nil {
		r.t.Fatalf("dump the issues: %v", err)
	}
	for rows.Next() {
		var key, at, status, tree, hold, heldFrom, awaiting string
		var slotted bool
		if err := rows.Scan(&key, &at, &status, &tree, &slotted, &hold, &heldFrom, &awaiting); err != nil {
			r.t.Fatal(err)
		}
		d.Issues = append(d.Issues, fmt.Sprintf("%s %s %s %s slot=%t hold=%s held_from=%s awaiting=%s", key, at, status, tree, slotted, hold, heldFrom, awaiting))
	}
	rows.Close()
	var state struct {
		Admission json.RawMessage `json:"admission"`
	}
	if err := json.Unmarshal(r.state(), &state); err != nil {
		r.t.Fatal(err)
	}
	d.Admission = timeless(state.Admission)
	set := map[string]bool{}
	for _, p := range r.notices.allAccepted()[sent:] {
		set[noticeOf(p)] = true
	}
	d.Notices = slices.Sorted(maps.Keys(set))
	return d
}

// noticeOf is a published notice's kind and issue, where its payload names them, else its topic.
func noticeOf(p listenerPublish) string {
	var named struct {
		Kind  string `json:"kind"`
		Issue string `json:"issue"`
	}
	if json.Unmarshal([]byte(p.Payload), &named) == nil && named.Kind != "" {
		return named.Kind + " " + named.Issue
	}
	return p.Topic
}

// allAccepted is every publish the listener took, oldest first.
func (l *noticeListener) allAccepted() []listenerPublish {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.accepted)
}

// timeless is raw with every member whose value is a time or holds one removed, and every list
// sorted, so two runs' admission blocks compare by their decisions alone.
func timeless(raw json.RawMessage) json.RawMessage {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return raw
	}
	encoded, _ := json.Marshal(stripTimes(value))
	return encoded
}

func stripTimes(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, member := range v {
			if text, ok := member.(string); ok && holdsTime(text) {
				continue
			}
			out[key] = stripTimes(member)
		}
		return out
	case []any:
		type sortable struct {
			value any
			text  string
		}
		sorted := make([]sortable, len(v))
		for n, item := range v {
			stripped := stripTimes(item)
			encoded, _ := json.Marshal(stripped)
			sorted[n] = sortable{value: stripped, text: string(encoded)}
		}
		sort.Slice(sorted, func(a, b int) bool { return sorted[a].text < sorted[b].text })
		items := make([]any, len(sorted))
		for n := range sorted {
			items[n] = sorted[n].value
		}
		return items
	default:
		return value
	}
}

// holdsTime says whether text is a time, or a summary line that names one (the slots line's
// `oldest <time>`).
func holdsTime(text string) bool {
	if _, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return true
	}
	return strings.Contains(text, "oldest ")
}

// ---- c-keeps-up ---------------------------------------------------------------------------------

// loadKeepsUpReport is what c-keeps-up read of one arm: each minute's consumer readings, the
// completions and their starts, the stage sample's medians, and the live records refresher's
// medians from its temporary timing line (the head's own, the base's through LOAD_BASE_PATCH).
type loadKeepsUpReport struct {
	loadRun
	Window         float64                 `json:"windowSeconds"`
	LoadStarted    time.Time               `json:"loadStarted"`
	Readings       [][]loadConsumerReading `json:"readings"`
	Completions    []loadCompletionTiming  `json:"completions"`
	StageMedians   map[string]float64      `json:"stageMedians"`
	Refreshes      int                     `json:"refreshes"`
	RefreshMedians map[string]float64      `json:"refreshMedians"`
	Passes         int                     `json:"passes"`
	OwedPasses     int                     `json:"owedPasses"`
}

// TestAdmissionPassLoadKeepsUp drives c-keeps-up: 30 minutes at R3's rates with the 20
// completions spread over the window, each consumer read every minute.
func TestAdmissionPassLoadKeepsUp(t *testing.T) {
	// Not parallel: it owns the one PostgreSQL, nats-server and tmux server the script started for this arm.
	r, run := newRun(t, func(scale float64) loadShape { return infraShape(scale, 0) })
	mix := loadMixOf(t)
	report := loadKeepsUpReport{}
	r.step("load", func() {
		window := r.in.windowOr(30 * time.Minute)
		report.Window = window.Seconds()
		var roots []*loadIssue
		for _, key := range r.seed.completions {
			roots = append(roots, r.seed.byKey[key])
		}
		r.resetRates()
		report.LoadStarted = time.Now()
		report.Completions = r.load(window, mix, roots, time.Minute, func() { report.Readings = append(report.Readings, r.readConsumers()) })
		report.Readings = append(report.Readings, r.readConsumers())
		run.Rates = r.rates(window)
	})
	log := r.readLog()
	stages := dispatchStages(log, nil)
	report.StageMedians = map[string]float64{
		"handler":   medianOf(stages, func(s loadStage) time.Duration { return s.Handler }),
		"lock_wait": medianOf(stages, func(s loadStage) time.Duration { return s.LockWait }),
		"turn_wait": medianOf(stages, func(s loadStage) time.Duration { return s.TurnWait }),
		"total":     medianOf(stages, func(s loadStage) time.Duration { return s.Total }),
	}
	report.Refreshes = len(log.Refreshes)
	report.RefreshMedians = map[string]float64{
		"lock_wait": medianOf(log.Refreshes, func(f loadRefresh) time.Duration { return f.LockWait }),
		"read":      medianOf(log.Refreshes, func(f loadRefresh) time.Duration { return f.Read }),
		"held":      medianOf(log.Refreshes, func(f loadRefresh) time.Duration { return f.Held }),
	}
	report.Passes = len(log.Passes)
	for _, p := range log.Passes {
		if p.Owed {
			report.OwedPasses++
		}
	}
	r.finish(run)
	report.loadRun = *run
	r.writeReport("c-keeps-up", report)
}

// ---- the judge ----------------------------------------------------------------------------------

// loadResult is one RESULT line.
type loadResult struct {
	check, arm, outcome, reason string
}

func (l loadResult) String() string {
	return fmt.Sprintf("RESULT %s %s %s %s", l.check, l.arm, l.outcome, l.reason)
}

// readReport reads the arm's report of mode under dir, and whether there is one.
func readReport[T any](t *testing.T, dir, arm, mode string) (T, bool) {
	var report T
	raw, err := os.ReadFile(filepath.Join(dir, arm, mode+".json"))
	if os.IsNotExist(err) {
		return report, false
	}
	if err != nil {
		t.Fatalf("read the %s report of %s: %v", arm, mode, err)
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("decode the %s report of %s: %v", arm, mode, err)
	}
	return report, true
}

// TestAdmissionPassLoadJudge reads the reports under ADMISSION_LOAD_REPORTS (base/ and head/, or one
// directory per delay for a calibration) and prints one RESULT line per check and arm, then the
// VERDICT: pass where every check run passed at the head and every base control failed as its
// negative control says; not-run where a check could not be judged (a rate under 95%, a rank
// fallback, a base that kept up); fail otherwise.
func TestAdmissionPassLoadJudge(t *testing.T) {
	// Not parallel: it prints the run's RESULT lines and VERDICT in one order, after both arms ran.
	dir := os.Getenv(loadReportsEnv)
	if dir == "" {
		t.Skipf("%s is unset; scripts/e2e/admission-pass-load.sh runs the judge over both arms' reports", loadReportsEnv)
	}
	if calibration, chosen := judgeCalibration(t, dir); calibration != nil {
		// A calibration's verdict is whether a delay reached production's pass time: each delay
		// below it is a reading, not a failure.
		for _, result := range calibration {
			fmt.Println(result)
		}
		if chosen {
			fmt.Println("VERDICT pass")
		} else {
			fmt.Println("VERDICT not-run no delay reached a median handler stage of 2.0 s")
		}
		return
	}
	var results []loadResult
	results = append(results, judgeSmoke(t, dir)...)
	results = append(results, judgeCoalesce(t, dir)...)
	results = append(results, judgeSameDecisions(t, dir)...)
	results = append(results, judgeKeepsUp(t, dir)...)
	for _, check := range strings.Fields(os.Getenv("ADMISSION_LOAD_CHECKS")) {
		base, haveBase := readReport[loadRun](t, dir, "base", check)
		head, haveHead := readReport[loadRun](t, dir, "head", check)
		for _, arm := range []string{"base", "head"} {
			if !slices.ContainsFunc(results, func(r loadResult) bool { return r.check == check && r.arm == arm }) {
				results = append(results, loadResult{check, arm, "not-run", "the driver produced no report"})
			}
		}
		if haveBase && haveHead {
			reason := ""
			switch {
			case !slices.Equal(base.SchemaVersion, head.SchemaVersion):
				reason = "the arms' schema_version rows differ"
			case base.DelayMs != head.DelayMs || !maps.Equal(base.Shape, head.Shape):
				reason = "the arms used different delays or generated seeds"
			case check != "smoke" && (base.Scale != 1 || head.Scale != 1):
				reason = "a measured check requires the full 3,600-issue seed"
			}
			if reason != "" {
				for n := range results {
					if results[n].check == check {
						results[n].outcome, results[n].reason = "not-run", reason
					}
				}
			}
		}
		// The calibrated delay is named in each result, as the plan asks.
		for n := range results {
			switch {
			case results[n].check != check:
			case results[n].arm == "base" && haveBase:
				results[n].reason += fmt.Sprintf("; delay %dms", base.DelayMs)
			case results[n].arm == "head" && haveHead:
				results[n].reason += fmt.Sprintf("; delay %dms", head.DelayMs)
			}
		}
	}
	if len(results) == 0 {
		t.Fatalf("%s holds no report", dir)
	}
	verdict := "pass"
	for _, result := range results {
		fmt.Println(result)
		control := isControl(result)
		switch {
		case result.outcome == "fail" && !control:
			verdict = "fail"
		case (result.outcome == "not-run" || result.outcome == "pass" && control) && verdict == "pass":
			verdict = "not-run"
		}
	}
	fmt.Printf("VERDICT %s\n", verdict)
}

// isControl says whether result is a base run whose check's negative control expects it to fail
// the rule: a failure there is the control holding, and a pass is a control that did not fail, so
// the check is not run.
func isControl(result loadResult) bool {
	return result.arm == "base" && (result.check == "c-coalesce" || result.check == "c-keeps-up")
}

// notRun is the reason a run cannot be judged, "" where it can: a publisher under 95% of its stated
// rate, or a daemon that took the rank fallback.
func notRun(run loadRun) string {
	for _, rate := range run.Rates {
		if !rate.Met {
			return fmt.Sprintf("the %s publisher reached %.3f/s of its stated %.1f/s, under 95%%", rate.Kind, rate.Reached, rate.Stated)
		}
	}
	if run.RankFallbacks > 0 {
		return "the daemon took the rank fallback: Dispatch served no delivery-rank route"
	}
	return ""
}

// judgeSmoke holds each arm's smoke to the parts it ran: the boots, the burst applied, the
// completions answered with their next start queued, the rates, the rank route, the stage sample,
// the refresh timing, the consumer read unavailable, and, on the head, the owed pass, the listed
// facts' own passes, and the planted failure's line and retry.
func judgeSmoke(t *testing.T, dir string) []loadResult {
	var results []loadResult
	for _, arm := range []string{"base", "head"} {
		report, ok := readReport[loadSmokeReport](t, dir, arm, "smoke")
		if !ok {
			continue
		}
		var missed []string
		need := func(held bool, what string) {
			if !held {
				missed = append(missed, what)
			}
		}
		need(report.Boots >= 2, "two boots")
		need(!report.Burst.LastApplied.IsZero(), "the burst applied")
		need(len(report.Completions) == report.Shape["completions"], "every completion driven")
		for _, c := range report.Completions {
			need(c.Status == 200 && c.Started, "completion "+c.Issue+" answered 200 with its next start queued")
		}
		need(report.RankFallbacks == 0, "no rank fallback")
		need(report.Unavailable != nil, "a consumer read unavailable")
		need(report.StageLines > 0, "stage sample lines")
		need(report.RefreshLines > 0, "refresh timing lines")
		need(report.Failure.Ended > 0, "a backend ended by the planted failure")
		need(report.Failure.Applied, "the failed event applied in the end")
		if arm == "head" {
			need(report.OwedPasses > 0, "an owed pass")
			for _, l := range report.Listed {
				own := false
				for _, p := range l.Passes {
					own = own || !p.Owed
				}
				need(own, "a pass of "+l.Fact)
			}
			need(len(report.Failure.Failures) > 0 && report.Failure.Retry != nil, "the owed pass's failure line and its retry")
			need(report.Failure.Retry == nil || report.Failure.Rest >= 2, "the failed pass's retry after the 2 s rest")
			took := false
			for _, c := range report.CompletionLines {
				took = took || c.HasTook && c.HasStarted && c.Started != ""
			}
			need(took, "a completion line with took and started")
		}
		reason := fmt.Sprintf("boots=%d launched=%d passes=%d owed=%d completions=%d live-reads=%d stage=%d refresh=%d", report.Boots, report.Launched,
			sumValues(report.Passes), report.OwedPasses, len(report.Completions), report.LiveReads.Calls, report.StageLines, report.RefreshLines)
		outcome := "pass"
		if why := notRun(report.loadRun); why != "" {
			outcome, reason = "not-run", why+"; "+reason
		} else if len(missed) > 0 {
			outcome, reason = "fail", "missing: "+strings.Join(missed, ", ")+"; "+reason
		}
		results = append(results, loadResult{"smoke", arm, outcome, reason})
	}
	return results
}

func sumValues(counts map[string]int) int {
	n := 0
	for _, v := range counts {
		n += v
	}
	return n
}

// judgeCalibration reads every calibration report under dir (one directory per delay, <n>ms) and
// prints each delay's median handler stage, and the smallest delay whose median is at least 2.0 s
// (production's 2.3 s pass); it answers nil where dir holds no calibration, and whether a delay
// reached that median.
func judgeCalibration(t *testing.T, dir string) ([]loadResult, bool) {
	entries, _ := os.ReadDir(dir)
	type reading struct {
		delay  int64
		report loadCalibrationReport
	}
	var readings []reading
	for _, entry := range entries {
		if report, ok := readReport[loadCalibrationReport](t, filepath.Join(dir, entry.Name()), "base", "calibration"); ok {
			readings = append(readings, reading{report.DelayMs, report})
		}
	}
	if len(readings) == 0 {
		return nil, false
	}
	sort.Slice(readings, func(a, b int) bool { return readings[a].delay < readings[b].delay })
	var results []loadResult
	chosen := int64(-1)
	var medians []string
	for _, r := range readings {
		outcome := "pass"
		why := notRun(r.report.loadRun)
		if r.report.Scale != 1 || r.report.Window != (5*time.Minute).Seconds() {
			why = "calibration requires the full seed and a 5-minute load"
		}
		if why != "" {
			outcome = "not-run"
		} else if r.report.MedianHandler < 2.0 {
			outcome = "fail"
		} else if chosen < 0 {
			chosen = r.delay
		}
		medians = append(medians, fmt.Sprintf("%dms=%.3fs", r.delay, r.report.MedianHandler))
		results = append(results, loadResult{"calibration", "base", outcome,
			fmt.Sprintf("delay=%dms median-handler=%.3fs facts=%d median-lock-wait=%.3fs %s", r.delay, r.report.MedianHandler, r.report.Facts, r.report.MedianLockWait, why)})
	}
	if chosen >= 0 {
		fmt.Printf("CALIBRATION delay=%dms\n", chosen)
	} else {
		fmt.Printf("CALIBRATION none medians=%s\n", strings.Join(medians, ","))
	}
	return results, chosen >= 0
}

// judgeCoalesce applies c-coalesce's pass rule to the head, and its negative control to the base.
func judgeCoalesce(t *testing.T, dir string) []loadResult {
	base, haveBase := readReport[loadCoalesceReport](t, dir, "base", "c-coalesce")
	head, haveHead := readReport[loadCoalesceReport](t, dir, "head", "c-coalesce")
	var results []loadResult
	if haveBase {
		calls := burstCalls(base.Burst)
		outcome, reason := "fail", fmt.Sprintf("%d live records reads from the burst's first publish to its last event's commit, at least one pass for each of its %d events", calls, len(base.Burst.Events))
		if calls < int64(len(base.Burst.Events)) {
			outcome, reason = "pass", fmt.Sprintf("only %d live records reads for %d events", calls, len(base.Burst.Events))
		}
		if why := notRun(base.loadRun); why != "" {
			outcome, reason = "not-run", why
		}
		if len(base.Burst.Events) != 50 || base.Burst.LastPublish.IsZero() || base.Burst.LastPublish.Sub(base.Burst.FirstPublish) > 2*time.Second || base.SeriesEnd.Sub(base.SeriesStart) < 10*time.Minute {
			outcome, reason = "not-run", "the control requires 50 events published within 2 s and a 10-minute series"
		}
		results = append(results, loadResult{"c-coalesce", "base", outcome, reason})
	}
	if !haveHead {
		return results
	}
	var failed []string
	if len(head.Burst.Events) != 50 || head.Burst.LastPublish.IsZero() || head.Burst.LastPublish.Sub(head.Burst.FirstPublish) > 2*time.Second {
		failed = append(failed, "the burst did not publish 50 events within 2 s")
	}
	if head.SeriesEnd.Sub(head.SeriesStart) < 10*time.Minute {
		failed = append(failed, "the Dispatch series ran for less than 10 minutes")
	}
	burstEnd := head.Burst.LastApplied
	inBurst, owedAfter := 0, 0
	for _, p := range head.Passes {
		if p.Fact == loadDispatchFact && !p.Began.Before(head.Burst.FirstPublish) && !p.Began.After(burstEnd) {
			inBurst++
		}
		if p.Owed && p.Began.After(head.Burst.FirstPublish) && p.Began.Before(head.SeriesStart) {
			owedAfter++
		}
	}
	if inBurst > 0 {
		failed = append(failed, fmt.Sprintf("%d Dispatch issue pass(es) began within the burst", inBurst))
	}
	if owedAfter > 2 {
		failed = append(failed, fmt.Sprintf("%d timed passes followed the burst before the series, more than 2", owedAfter))
	}
	stage := "no stage sample at this head"
	if len(head.BurstHandler) > 0 {
		baseMedian := 0.0
		if haveBase {
			sorted := slices.Clone(base.BurstHandler)
			sort.Float64s(sorted)
			if len(sorted) > 0 {
				baseMedian = sorted[len(sorted)/2]
				if len(sorted)%2 == 0 {
					baseMedian = (sorted[len(sorted)/2-1] + baseMedian) / 2
				}
			}
		}
		over := 0
		for _, h := range head.BurstHandler {
			if baseMedian == 0 || h >= baseMedian/10 {
				over++
			}
		}
		stage = fmt.Sprintf("%d of %d burst handlers at or above a tenth of the base's median %.3fs", over, len(head.BurstHandler), baseMedian)
		if over > 0 || len(head.BurstHandler) < len(head.Burst.Events) {
			failed = append(failed, stage)
		}
	}
	violations := restViolations(head.Passes, head.SeriesStart, head.SeriesEnd)
	if len(violations) > 0 {
		failed = append(failed, fmt.Sprintf("%d owed pass(es) of the series began before the rest: %s", len(violations), strings.Join(violations, "; ")))
	}
	for _, l := range head.Listed {
		if why := ownTransaction(l, head.Passes); why != "" {
			failed = append(failed, why)
		}
	}
	outcome := "pass"
	reason := fmt.Sprintf("no Dispatch issue pass in the burst, %d timed passes before the series, %s, the rest kept over %d owed passes, %d listed facts in their own passes",
		owedAfter, stage, countOwed(head.Passes, head.SeriesStart, head.SeriesEnd), len(head.Listed))
	if len(failed) > 0 {
		outcome, reason = "fail", strings.Join(failed, "; ")
	}
	if why := notRun(head.loadRun); why != "" {
		outcome, reason = "not-run", why
	}
	results = append(results, loadResult{"c-coalesce", "head", outcome, reason})
	return results
}

// burstCalls is the live records read's calls from the sample before the burst's first publish to
// the first sample at or after its last event's commit.
func burstCalls(b loadBurst) int64 {
	var first, last *loadStatementSample
	for n := range b.Samples {
		s := &b.Samples[n]
		if !s.At.After(b.FirstPublish) {
			first = s
		}
		if last == nil && !s.At.Before(b.LastApplied) {
			last = s
		}
	}
	if first == nil || last == nil {
		return 0
	}
	return last.Calls - first.Calls
}

// restViolations is each owed pass of passes beginning in [from, to) that began sooner than
// max(2 s, the last pass's duration) after the last pass of any kind before it ended.
func restViolations(passes []loadPass, from, to time.Time) []string {
	sorted := slices.Clone(passes)
	sort.Slice(sorted, func(a, b int) bool { return sorted[a].Began.Before(sorted[b].Began) })
	var violations []string
	for n := 1; n < len(sorted); n++ {
		p, last := sorted[n], sorted[n-1]
		if !p.Owed || p.Began.Before(from) || !p.Began.Before(to) {
			continue
		}
		rest := max(2*time.Second, last.Duration)
		if gap := p.Began.Sub(last.Ended()); gap < rest {
			violations = append(violations, fmt.Sprintf("%s began %s after the end of %s, its rest %s", p.Began.Format(time.RFC3339Nano), gap, last.Fact, rest))
		}
	}
	return violations
}

// countOwed is the owed passes beginning in [from, to).
func countOwed(passes []loadPass, from, to time.Time) int {
	n := 0
	for _, p := range passes {
		if p.Owed && !p.Began.Before(from) && p.Began.Before(to) {
			n++
		}
	}
	return n
}

// ownTransaction is why l's fact did not run its pass in its own transaction, "" where it did: a
// pass line of its fact, not owed, after it was driven, with no owed pass beginning between the
// fact's transaction (its processed event, where it has one) and that pass's end.
func ownTransaction(l loadListed, passes []loadPass) string {
	var own *loadPass
	for n := range l.Passes {
		if !l.Passes[n].Owed {
			own = &l.Passes[n]
			break
		}
	}
	if own == nil {
		return l.Fact + " ran no pass of its own after it was driven"
	}
	from := l.Driven
	if !l.Processed.IsZero() {
		from = l.Processed
		if own.Began.Before(l.Processed) {
			return fmt.Sprintf("%s's pass began before its transaction", l.Fact)
		}
	}
	for _, p := range passes {
		if p.Owed && p.Began.After(from) && p.Began.Before(own.Ended()) {
			return fmt.Sprintf("an owed pass began between %s's transaction and its pass", l.Fact)
		}
	}
	return ""
}

// judgeSameDecisions compares the head's dump after each step with the base's, and holds both arms
// to the restart's admission by the boot's own passes.
func judgeSameDecisions(t *testing.T, dir string) []loadResult {
	base, haveBase := readReport[loadSameDecisionsReport](t, dir, "base", "c-same-decisions")
	head, haveHead := readReport[loadSameDecisionsReport](t, dir, "head", "c-same-decisions")
	var results []loadResult
	if haveBase {
		outcome, reason := "pass", fmt.Sprintf("%d steps dumped; after the restart %s admitted", len(base.Steps), base.Restart.Root)
		if !base.Restart.Admitted {
			outcome, reason = "fail", fmt.Sprintf("after the restart %s was not admitted", base.Restart.Root)
		}
		if why := notRun(base.loadRun); why != "" {
			outcome, reason = "not-run", why
		}
		results = append(results, loadResult{"c-same-decisions", "base", outcome, reason})
	}
	if !haveHead {
		return results
	}
	if !haveBase {
		return append(results, loadResult{"c-same-decisions", "head", "not-run", "no base report to compare with"})
	}
	var failed []string
	for n, step := range head.Steps {
		if n >= len(base.Steps) || base.Steps[n].Name != step.Name {
			failed = append(failed, "step "+step.Name+" has no base step")
			continue
		}
		if diff := dumpDiff(base.Steps[n].Dump, step.Dump); diff != "" {
			failed = append(failed, step.Name+": "+diff)
		}
	}
	switch {
	case !head.Restart.OwedAtStop:
		failed = append(failed, "the restart's pass was not owed at the stop")
	case !head.Restart.Admitted:
		failed = append(failed, "after the restart "+head.Restart.Root+" was not admitted")
	case head.Restart.AdmittedBy == nil || (head.Restart.AdmittedBy.Fact != loadListedFacts[4] && head.Restart.AdmittedBy.Fact != loadListedFacts[5]):
		failed = append(failed, fmt.Sprintf("after the restart %s was admitted by %s, not by the boot's pass or the rank read it asks for", head.Restart.Root, factOf(head.Restart.AdmittedBy)))
	}
	switch {
	case len(head.Failure.Failures) == 0 || head.Failure.Retry == nil:
		failed = append(failed, "the planted failure wrote no failure line or no retry")
	case head.Failure.Rest < 2:
		failed = append(failed, fmt.Sprintf("the planted failure's retry began %.3fs after the failure, inside the 2 s rest", head.Failure.Rest))
	}
	outcome, reason := "pass", fmt.Sprintf("%d steps' dumps equal the base's; the planted failure retried after %.3fs; after the restart %s admitted by %s",
		len(head.Steps), head.Failure.Rest, head.Restart.Root, factOf(head.Restart.AdmittedBy))
	if len(failed) > 0 {
		outcome, reason = "fail", strings.Join(failed, "; ")
	}
	if why := notRun(head.loadRun); why != "" {
		outcome, reason = "not-run", why
	}
	return append(results, loadResult{"c-same-decisions", "head", outcome, reason})
}

func factOf(p *loadPass) string {
	if p == nil {
		return "none"
	}
	return p.Fact
}

// dumpDiff is the first difference of two dumps, "" where they are equal.
func dumpDiff(base, head loadDump) string {
	if !slices.Equal(base.Issues, head.Issues) {
		for n := range max(len(base.Issues), len(head.Issues)) {
			b, h := "", ""
			if n < len(base.Issues) {
				b = base.Issues[n]
			}
			if n < len(head.Issues) {
				h = head.Issues[n]
			}
			if b != h {
				return fmt.Sprintf("issue %q at the base, %q at the head", b, h)
			}
		}
	}
	if string(base.Admission) != string(head.Admission) {
		return fmt.Sprintf("admission %s at the base, %s at the head", base.Admission, head.Admission)
	}
	if !slices.Equal(base.Notices, head.Notices) {
		return fmt.Sprintf("notices %v at the base, %v at the head", base.Notices, head.Notices)
	}
	return ""
}

// judgeKeepsUp applies c-keeps-up's pass rule to each arm: over the last 20 minutes each consumer's
// next message under 60 s old, its final pending count no greater than its first, and the next
// role's start within 5 s at p95 (the 19th of 20). The base must show the specified lag-and-growth
// negative control; a failure of another criterion alone is not that control.
func judgeKeepsUp(t *testing.T, dir string) []loadResult {
	var results []loadResult
	baseControl := false
	for _, arm := range []string{"base", "head"} {
		report, ok := readReport[loadKeepsUpReport](t, dir, arm, "c-keeps-up")
		if !ok {
			continue
		}
		failed, summary := keepsUp(report)
		outcome, reason := "pass", summary
		if len(failed) > 0 {
			outcome, reason = "fail", strings.Join(failed, "; ")+"; "+summary
		}
		if arm == "base" {
			baseControl = keepsUpControlFailed(report)
		} else if !baseControl {
			outcome, reason = "not-run", "the base did not show Dispatch or wake lag above 60 s with growing pending; "+reason
		}
		if why := notRun(report.loadRun); why != "" {
			outcome, reason = "not-run", why
		}
		if report.Window != (30 * time.Minute).Seconds() {
			outcome, reason = "not-run", "c-keeps-up requires a 30-minute load"
		}
		results = append(results, loadResult{"c-keeps-up", arm, outcome, reason})
	}
	return results
}

// keepsUp is what of c-keeps-up's rule report breaks, and a summary of its readings.
func keepsUp(report loadKeepsUpReport) ([]string, string) {
	var failed []string
	from := report.LoadStarted.Add(time.Duration(report.Window*float64(time.Second)) - 20*time.Minute)
	var lags []string
	for _, name := range loadConsumers {
		var first, last *loadConsumerReading
		samples := 0
		worstAge := 0.0
		for _, minute := range report.Readings {
			for n := range minute {
				c := &minute[n]
				if c.Consumer != name || c.At.Before(from) {
					continue
				}
				samples++
				if c.Error != "" {
					failed = append(failed, name+" could not be read: "+c.Error)
				}
				if first == nil {
					first = c
				}
				last = c
				worstAge = max(worstAge, c.NextAge)
			}
		}
		if first == nil {
			failed = append(failed, name+" was never read")
			continue
		}
		if samples < 20 {
			failed = append(failed, fmt.Sprintf("%s has only %d minute readings over the last 20 minutes", name, samples))
		}
		if worstAge >= 60 {
			failed = append(failed, fmt.Sprintf("%s's next message was %.0fs old", name, worstAge))
		}
		if last.Pending > first.Pending {
			failed = append(failed, fmt.Sprintf("%s's pending grew from %d to %d", name, first.Pending, last.Pending))
		}
		lags = append(lags, fmt.Sprintf("%s age<=%.0fs pending %d->%d", strings.TrimPrefix(name, "legion-go-"+loadProject+"-"), worstAge, first.Pending, last.Pending))
	}
	var latencies []float64
	for _, c := range report.Completions {
		if c.Started {
			latencies = append(latencies, c.Latency)
		} else {
			latencies = append(latencies, math.Inf(1))
		}
	}
	sort.Float64s(latencies)
	p95 := math.Inf(1)
	if len(latencies) >= 20 {
		p95 = latencies[18]
	} else if len(latencies) > 0 {
		p95 = latencies[int(math.Ceil(0.95*float64(len(latencies))))-1]
	}
	if len(latencies) < report.Shape["completions"] || p95 > 5 {
		failed = append(failed, fmt.Sprintf("the next role's start p95 is %.3fs over %d completions", p95, len(latencies)))
	}
	return failed, fmt.Sprintf("%s; start p95 %.3fs over %d completions", strings.Join(lags, ", "), p95, len(latencies))
}

// keepsUpControlFailed is the negative control the plan requires, independent of completion
// latency or missing data: Dispatch or wake must grow pending and exceed 60 s of lag.
func keepsUpControlFailed(report loadKeepsUpReport) bool {
	for _, name := range []string{loadConsumers[0], loadConsumers[2]} {
		var first, last *loadConsumerReading
		worst := 0.0
		for _, minute := range report.Readings {
			for n := range minute {
				c := &minute[n]
				if c.Consumer != name || c.Error != "" {
					continue
				}
				if first == nil {
					first = c
				}
				last = c
				worst = max(worst, c.NextAge)
			}
		}
		if first != nil && last.Pending > first.Pending && worst > 60 {
			return true
		}
	}
	return false
}
