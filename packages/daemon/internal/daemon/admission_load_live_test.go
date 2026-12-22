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
//   - TestAdmissionPassLoadCoalesce (c-coalesce): 50 Dispatch issue events in 2 s, the listed
//     facts, then 10 minutes of Dispatch events at 1/s.
//   - TestAdmissionPassLoadSameDecisions (c-same-decisions): the scripted steps, with a dump after
//     each one.
//   - TestAdmissionPassLoadKeepsUp (c-keeps-up): 30 minutes at R3's rates with 20 completions.

package daemon

import (
	"cmp"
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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The pass lines' fact names of the kinds the rig drives (admit's PassReport.Fact, the fact's Go
// type).
var (
	loadOwedFact     = fmt.Sprintf("%T", intake.OwedPass{})
	loadDispatchFact = fmt.Sprintf("%T", intake.DispatchIssue{})
)

// loadListedFacts is each listed fact c-coalesce drives, in its order, by its pass line's fact. The
// controller's tick is the restart's boot's first tick, a minute after its runtime starts, so it
// comes after the facts of the restart.
var loadListedFacts = []string{
	fmt.Sprintf("%T", intake.P0BoundChanged{}), loadDispatchFact, fmt.Sprintf("%T", intake.ProjectUpdated{}),
	fmt.Sprintf("%T", intake.DaemonBooted{}), fmt.Sprintf("%T", intake.RankDecisionRead{}),
	fmt.Sprintf("%T", intake.DispatchConsumerPosition{}), fmt.Sprintf("%T", intake.ControllerTick{}),
}

// loadSettle is how long each step of c-same-decisions settles, on both arms alike: at least the
// rest, one pass, one rank read and its pass at INFRA's size. The daemon's rest is twice the summed
// passes of its cycle, never less than 2 s, so at X = 1.5 s that is about 2 × (2.3 + 2.5) + 2.3 +
// 2.5 ≈ 14.4 s, and 30 s leaves it a margin.
const loadSettle = 30 * time.Second

// loadRun is what every mode's report starts with: the arm, its binary, the rig's model of
// production's pass (the round-trip delay, Y inside each live records read, X inside each pass's
// read, and the sha256 of the patch that adds both and of the turn and rank patches the arm ran
// with, none for none), the seed, the boots, launches, rank fallbacks and controller ticks of the
// run, with the rates its publishers reached over its load window.
type loadRun struct {
	Arm             string            `json:"arm"`
	Legion          string            `json:"legion"`
	Commit          string            `json:"commit"`
	DelayMs         int64             `json:"delayMs"`
	LiveIssuesSleep float64           `json:"liveIssuesSleepSeconds"`
	PassReadSleep   float64           `json:"passReadSleepSeconds"`
	SleepPatch      string            `json:"sleepPatch"`
	TurnPatch       string            `json:"turnPatch"`
	RankPatch       string            `json:"rankPatch"`
	Scale           float64           `json:"scale"`
	Shape           map[string]int    `json:"shape"`
	Boots           int               `json:"boots"`
	Launched        int               `json:"launched"`
	RankFallbacks   int               `json:"rankFallbacks"`
	Rates           []loadRateReading `json:"rates,omitempty"`
	GitHubMix       *loadGitHubMix    `json:"githubMix,omitempty"`
	Started         time.Time         `json:"started"`
	Ended           time.Time         `json:"ended"`
	SchemaVersion   []int64           `json:"schemaVersions"`
	LiveReads       loadStatementSum  `json:"liveReads"`
	RefreshLines    int               `json:"refreshLines"`
	// These measurements come only from the base arm's retained stage sample.
	StageFacts    int     `json:"stageFacts"`
	MedianHandler float64 `json:"medianHandlerSeconds"`
	// BootFree is the free slots the state route showed at the first boot's settle, which the
	// seed's free must equal (freeAtBoot).
	BootFree int `json:"bootFree"`
	// Ticks is every controller tick the daemon applied in the run (loadRig.ticks).
	Ticks []loadTick `json:"ticks"`
	// TurnHoldLong is the turn patch's threshold, and TurnHolds and LongestTurnHolds its lines:
	// how many facts held the fact turn longer, and the ten that held it longest.
	TurnHoldLong     float64        `json:"turnHoldLongSeconds"`
	TurnHolds        int            `json:"turnHolds"`
	LongestTurnHolds []loadTurnHold `json:"longestTurnHolds"`
	// RankReads is every line of the rank patch: each ask the rank reader took, in the log's order.
	RankReads []loadRankRead `json:"rankReads"`
	// NotStored is the lines of the daemon's log naming a Dispatch event it dropped because its
	// read-back found no event Dispatch stores of that id (loadNotStoredMsg): load the run
	// published that the daemon never applied, so the judge records the arm as not run
	// (notStoredResult).
	NotStored int `json:"notStored"`
}

// loadTick is one controller tick the daemon applied: its processed event
// (controller-tick:<project>:<boot>:<ns>, daemon's applyControllerTick) and the start of the
// transaction that applied it.
type loadTick struct {
	EventID string    `json:"eventId"`
	At      time.Time `json:"at"`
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
	run := &loadRun{Arm: in.arm, Legion: in.legion, Commit: in.commit, DelayMs: in.delay.Milliseconds(),
		LiveIssuesSleep: in.liveIssuesSleep.Seconds(), PassReadSleep: in.passReadSleep.Seconds(), SleepPatch: in.sleepPatch, TurnPatch: in.turnPatch,
		RankPatch: in.rankPatch, Scale: in.scale, Started: time.Now(),
		GitHubMix: in.githubMix,
		Shape: map[string]int{"live": s.live, "line": s.line, "holders": s.holders, "p0Holders": s.p0Holders, "cap": s.cap, "free": s.free,
			"completions": s.completions, "reviewers": s.reviewers}}
	r.resetStatements()
	// The boot's first tick applies before any step begins, so no tick falls inside a burst or a
	// load window: the next comes loadControllerWake later, after the run's longest window.
	r.step("boot", func() {
		r.boot()
		r.settleBoot()
		r.awaitFirstTick()
		run.BootFree = r.freeAtBoot()
	})
	return r, run
}

// settleBoot waits for the boot's own work to end: the boot's two facts applied (bootApplied),
// every consumer made, the Dispatch consumer holding nothing back, and the boot's rank read
// answered (no rank still asked for), within 15 minutes, and fails the run where it does not. It
// reads JetStream alone, not the state route or pg_stat_statements, which the settle needs nothing
// of.
func (r *loadRig) settleBoot() {
	started := time.Now()
	if !testwait.Holds(15*time.Minute, time.Second, func() bool {
		for _, reading := range r.jetStreamReadings() {
			if reading.Error != "" || reading.Pending > 0 {
				return false
			}
		}
		return r.bootApplied()
	}) {
		r.t.Fatalf("the boot did not settle within 15 minutes: a consumer is behind or the boot's facts are not applied; see %s", r.logPath)
	}
	r.note("the boot settled in %s (consumers caught up and the boot's facts applied)", time.Since(started).Round(time.Second))
}

// awaitFirstTick waits up to 5 minutes for the last boot's first controller tick, which the daemon
// applies a minute after its runtime starts (firstControllerTick), and answers it. It fails the
// run where none applies.
func (r *loadRig) awaitFirstTick() loadTick {
	var tick loadTick
	if !testwait.Holds(5*time.Minute, time.Second, func() bool {
		ticks := r.ticks()
		if len(ticks) == 0 || ticks[len(ticks)-1].At.Before(r.booted) {
			return false
		}
		tick = ticks[len(ticks)-1]
		return true
	}) {
		r.t.Fatalf("boot %d applied no controller tick within 5 minutes; see %s", r.boots, r.logPath)
	}
	r.note("boot %d's first controller tick applied at %s, %s after its start (%s)", r.boots, tick.At.UTC().Format(time.RFC3339Nano),
		tick.At.Sub(r.booted).Round(time.Millisecond), tick.EventID)
	return tick
}

// ticks is every controller tick the daemon applied, oldest first: the processed events of the
// controller's source whose id is a tick's, each with its transaction's start.
func (r *loadRig) ticks() []loadTick {
	rows, err := r.pool.Query(r.t.Context(), `select event_id, processed_at from processed_events
		where source = 'controller' and event_id like 'controller-tick:%' order by processed_at`)
	if err != nil {
		r.t.Fatalf("read the controller ticks: %v", err)
	}
	ticks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (loadTick, error) {
		var tick loadTick
		return tick, row.Scan(&tick.EventID, &tick.At)
	})
	if err != nil {
		r.t.Fatalf("read the controller ticks: %v", err)
	}
	return ticks
}

// ticksWithin is the event ids of the ticks applied in [from, to].
func ticksWithin(ticks []loadTick, from, to time.Time) []string {
	var within []string
	for _, tick := range ticks {
		if !tick.At.Before(from) && !tick.At.After(to) {
			within = append(within, tick.EventID)
		}
	}
	return within
}

// bootApplied is whether every boot of the run has applied its own facts: internal/daemon's
// runBooted applies the boot's DaemonBooted fact, under an id of the boot (`boot:<project>:<n>`),
// and then the repair of the owners' acceptances, beside the serving API and under the fact lock.
// The repair is applied under the one id the project keeps for it (`owners-acceptance-repair:
// <project>`, repairOwnersAcceptances), so the first boot writes its processed_events row and
// every later boot's apply is a duplicate that writes none; an arm whose daemon still names the
// repair by its boot (`owners-acceptance-repair:<project>:<n>`) writes one a boot. So each boot's
// own boot fact and at least one repair row must be there. At INFRA's size the boot fact's pass
// over the whole project holds the fact lock for tens of seconds, and tens of seconds more for
// each millisecond of round trip, so a reading before it ends reads a daemon whose every fact
// still waits behind its boot.
func (r *loadRig) bootApplied() bool {
	var boots, repairs int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) filter (where event_id like $1),
		count(*) filter (where event_id = $2 or event_id like $2 || ':%')
		from processed_events where source = 'daemon'`,
		"boot:"+loadProject+":%", "owners-acceptance-repair:"+loadProject).Scan(&boots, &repairs); err != nil {
		r.t.Fatalf("read whether the boot's facts are applied: %v", err)
	}
	return boots >= r.boots && repairs > 0
}

// freeAtBoot is the free slots the state route shows once the first boot's own passes have run
// (one settle after the boot settled): its admission block's cap, less the slots in use,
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
	run.RefreshLines, run.NotStored = len(log.Refreshes), len(log.NotStored)
	if run.NotStored > 0 {
		r.note("the daemon dropped %d Dispatch event(s) its read-back found not stored (%q lines)", run.NotStored, loadNotStoredMsg)
	}
	if run.StageFacts == 0 {
		handlers := dispatchStageHandlers(log.Stages, loadConsumers[0], loadDispatchFact, time.Time{}, time.Time{})
		run.StageFacts, run.MedianHandler = len(handlers), medianDuration(handlers)
	}
	calls, total := r.liveIssueCalls()
	run.LiveReads = loadStatementSum{Calls: calls, TotalMs: float64(total) / float64(time.Millisecond)}
	run.Ticks = r.ticks()
	run.TurnHoldLong, run.TurnHolds, run.LongestTurnHolds = r.in.turnHoldLong.Seconds(), len(log.TurnHolds), longestTurnHolds(log.TurnHolds, 10)
	run.RankReads = log.RankReads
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
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read schema_version: %v", err)
	}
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
	var err error
	if b.Samples, err = samples(); err != nil {
		r.t.Fatalf("sample the live records read through the burst: %v", err)
	}
	r.note("published %d Dispatch issue events in %s; the last was applied %s after the first publish", len(b.Events),
		b.LastPublish.Sub(b.FirstPublish).Round(time.Millisecond), b.LastApplied.Sub(b.FirstPublish).Round(time.Millisecond))
	return b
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

// completionRoots is the seed's completion roots, whose planners the load completes.
func (r *loadRig) completionRoots() []*loadIssue {
	roots := make([]*loadIssue, 0, len(r.seed.completions))
	for _, key := range r.seed.completions {
		roots = append(roots, r.seed.byKey[key])
	}
	return roots
}

// driveListed drives c-coalesce's listed facts in their order (loadListedFacts): the operator's P0
// bound set to the P0 holders seeded, the first unblocked root of the line (firstWaiting) moved
// under a running tree, Dispatch's project.updated, a restart with a new root published while the
// daemon is down, so the boot's catch-up holds it until the consumer reads the stream, the rank
// read the boot asks for, the Dispatch consumer position that releases the hold, and the restart's
// first controller tick, a minute after its runtime starts (awaitFirstTick), measured from its
// processed event as each Dispatch fact is from its own.
func (r *loadRig) driveListed() []loadListed {
	var listed []loadListed
	record := func(fact, source, eventID string, driven time.Time, bound time.Duration) {
		l := loadListed{Fact: fact, Driven: driven, EventID: eventID}
		if r.in.arm == "base" {
			// The base writes no pass line: its wait is a settle.
			bound = min(bound, 10*time.Second)
		}
		// A fact with a processed event waits for a pass from its own transaction on (listedOwnPass):
		// another fact of its type may run a pass between when it was driven and that transaction.
		since := driven
		if eventID != "" {
			l.Processed, _ = r.processedAt(source, eventID)
			if !l.Processed.IsZero() {
				since = l.Processed
			}
		}
		l.Passes = r.awaitPass(fact, since, bound)
		r.note("%s driven at %s, its transaction from %s: %d pass line(s) of it since", fact, driven.Format(time.RFC3339Nano),
			since.Format(time.RFC3339Nano), len(l.Passes))
		listed = append(listed, l)
	}
	driven := time.Now()
	r.setP0Bound(r.seed.shape.p0Holders)
	record(loadListedFacts[0], "", "", driven, time.Minute)

	moved := r.issue(r.firstWaiting())
	tree := r.seed.byKey[r.seed.holders[len(r.seed.holders)-1]]
	moved.parent = tree.key
	driven = time.Now()
	id := r.publishIssue(moved)
	r.awaitProcessed("dispatch", 2*time.Minute, id)
	record(loadListedFacts[1], "dispatch", id, driven, time.Minute)

	driven = time.Now()
	project := r.publishProjectUpdated(2)
	r.awaitProcessed("dispatch", 2*time.Minute, project)
	record(loadListedFacts[2], "dispatch", project, driven, time.Minute)

	// The held root is a root the step mints while the daemon is down, so no blocker holds it.
	held := r.seed.newRoot(false)
	r.stop()
	behind := r.publishIssue(held)
	driven = time.Now()
	r.boot()
	record(loadListedFacts[3], "", "", driven, 3*time.Minute)
	record(loadListedFacts[4], "", "", driven, 3*time.Minute)
	r.awaitProcessed("dispatch", 5*time.Minute, behind)
	record(loadListedFacts[5], "dispatch", behind, driven, 3*time.Minute)

	tick := r.awaitFirstTick()
	record(loadListedFacts[6], "controller", tick.EventID, tick.At, 3*time.Minute)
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
// failure lines the head wrote, the timer's owed pass that retried the failed pass after the rest
// (retryOf), how long the failed pass's read ran before its backend was ended, every attempt the
// head took before that retry, and whether the event was applied in the end.
type loadPlantedFailure struct {
	EventID    string            `json:"eventId"`
	Published  time.Time         `json:"published"`
	Ended      int               `json:"backendsEnded"`
	Failures   []loadOwedFailure `json:"failures"`
	Retry      *loadPass         `json:"retry,omitempty"`
	Applied    bool              `json:"applied"`
	Rest       float64           `json:"restSeconds"`
	FailedRead float64           `json:"failedReadSeconds"`
	Attempts   []string          `json:"attempts,omitempty"`
}

// TestAdmissionPassLoadSmoke runs every part of the rig once on a small seed.
//
//nolint:paralleltest // it owns the one PostgreSQL, nats-server and tmux server the script started for this arm.
func TestAdmissionPassLoadSmoke(t *testing.T) {
	r, run := newRun(t, func(scale float64) loadShape { return infraShape(scale, 1) })
	report := loadSmokeReport{}
	mix := loadMixOf(t)
	r.step("burst", func() {
		report.Burst = r.burst(map[loadClass]int{classLine: 2, classHolder: 2, classOther: 1, classOutOfTodo: 1, classTodoUnlabelled: 2, classNewRoot: 2}, 2*time.Second)
	})
	r.step("listed-facts", func() { report.Listed = r.driveListed() })
	r.step("planted-failure", func() { report.Failure = r.plantFailure() })
	r.step("load", func() {
		window := cmp.Or(r.in.window, 2*time.Minute)
		r.resetRates()
		report.Completions = r.load(window, mix, r.completionRoots(), 30*time.Second, func() { report.Consumers = append(report.Consumers, r.readConsumers()) })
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
// On the base the event runs its own pass in its own transaction: the driver locks before the
// event and ends the backend running that read, ending the transaction and its pass, then lets the
// lock go and waits for the event's retry. On the head the event owes its pass, which the timer
// runs after the rest from the last pass; the failed pass leaves it owed, and the plan reads the
// timer's own owed pass after the rest as its retry. A listed fact's own pass that comes first pays
// the owe too, which is right but exercises no retry, so the head plants only once its launches
// have settled (launchesUnsettled), publishes nothing else until the retry is read, and plants
// again, up to 3 times, where a listed fact's pass paid the owe first, naming that fact for each
// attempt.
func (r *loadRig) plantFailure() loadPlantedFailure {
	if r.in.arm == "base" {
		return r.plantOnce(0)
	}
	var attempts []string
	for attempt := range 3 {
		var unsettled string
		if !testwait.Holds(5*time.Minute, time.Second, func() bool { unsettled = r.launchesUnsettled(); return unsettled == "" }) {
			r.t.Fatalf("the daemon's launches did not settle within 5 minutes: %s", unsettled)
		}
		failure := r.plantOnce(attempt)
		switch {
		case len(failure.Failures) == 0:
			attempts = append(attempts, fmt.Sprintf("attempt %d: the owed pass wrote no failure line", attempt+1))
		case failure.Retry == nil:
			attempts = append(attempts, fmt.Sprintf("attempt %d: no pass paid the failed pass's owe within a minute", attempt+1))
		case !failure.Retry.Owed || failure.Retry.Fact != loadOwedFact:
			attempts = append(attempts, fmt.Sprintf("attempt %d: %s's own pass paid the owe before the timer", attempt+1, failure.Retry.Fact))
		default:
			failure.Attempts = attempts
			return failure
		}
		r.note("planted failure %s", attempts[len(attempts)-1])
		if attempt == 2 {
			failure.Retry, failure.Attempts = nil, attempts
			return failure
		}
	}
	return loadPlantedFailure{}
}

// plantOnce is one planted failure, on the attempt-th pair of slot holders after the middle of the
// seed's: a priming event and the failing one, the same on both arms.
func (r *loadRig) plantOnce(attempt int) loadPlantedFailure {
	middle := len(r.seed.holders)/2 + 2*attempt
	holder, prime := r.seed.byKey[r.seed.holders[middle]], r.seed.byKey[r.seed.holders[middle+1]]
	failure := loadPlantedFailure{}
	before := len(r.readLog().OwedFailures)
	since := time.Now()
	r.publishIssue(prime)
	var read time.Time
	if r.in.arm == "base" {
		time.Sleep(3 * time.Second)
		release := r.lockSlots()
		failure.Published = time.Now()
		failure.EventID = r.publishIssue(holder)
		failure.Ended, read = r.terminatePasses(5*time.Second, func(ended int) bool { return ended > 0 })
		release()
	} else {
		r.awaitLog(time.Minute, func(log loadLog) bool { return countOwed(log.Passes, since, time.Now().Add(time.Hour)) > 0 })
		failure.Published = time.Now()
		failure.EventID = r.publishIssue(holder)
		r.awaitProcessed("dispatch", 2*time.Minute, failure.EventID)
		release := r.lockSlots()
		failure.Ended, read = r.terminatePasses(30*time.Second, func(int) bool { return len(r.readLog().OwedFailures) > before })
		release()
	}
	log, _ := r.awaitLog(time.Minute, func(log loadLog) bool {
		if r.in.arm == "base" {
			_, applied := r.processedAt("dispatch", failure.EventID)
			return applied
		}
		failed := log.OwedFailures[before:]
		return len(failed) > 0 && retryOf(log.Passes, failed[len(failed)-1].At) != nil
	})
	_, failure.Applied = r.processedAt("dispatch", failure.EventID)
	failure.Failures = log.OwedFailures[before:]
	if len(failure.Failures) > 0 {
		failedAt := failure.Failures[len(failure.Failures)-1].At
		if !read.IsZero() {
			failure.FailedRead = failedAt.Sub(read).Seconds()
		}
		if failure.Retry = retryOf(log.Passes, failedAt); failure.Retry != nil {
			failure.Rest = failure.Retry.Began.Sub(failedAt).Seconds()
		}
	}
	r.note("planted failure: %d backend(s) ended, %d failure line(s), paid by %s %.3fs after the failure (the rest the timer kept), the planted read ran %.3fs, the event applied %t",
		failure.Ended, len(failure.Failures), factOf(failure.Retry), failure.Rest, failure.FailedRead, failure.Applied)
	return failure
}

// retryOf is the pass that paid the owe a pass that failed at failedAt left: the first pass line
// that began after it with a paid count above the last pass's that committed before it. The paid
// count only grows within a boot and starts again at each boot, so the count paid at the failure is
// the last committed pass's, not the largest of the log's. The failed owed pass leaves its count
// owed; the timer's next owed pass pays it after the rest, unless a listed fact's own pass comes
// first and pays it (plantFailure plants again then).
func retryOf(passes []loadPass, failedAt time.Time) *loadPass {
	var last *loadPass
	for i := range passes {
		if !passes[i].Ended().After(failedAt) && (last == nil || passes[i].Ended().After(last.Ended())) {
			last = &passes[i]
		}
	}
	var paid uint64
	if last != nil {
		paid = last.Paid
	}
	for _, p := range passes {
		if p.Began.After(failedAt) && p.Paid > paid {
			return &p
		}
	}
	return nil
}

// launchesUnsettled says why a launch could still pay the owe before the timer, or returns "".
// A queued claim counts only if it has a start row: the seed also keeps queued claims with no
// process and no start due. A completion root's planner counts until its current confirmation
// commits or fails. A confirmation anywhere in the project also counts while its processed_at,
// or its failure, falls in the last five seconds. A planner's confirmation is read
// under the daemon's own event id, task-confirmed:<claim>:<the id of its pending delivery> or,
// with no pending delivery, :<the claim's generation> (workflow_supervision.go's taskConfirmed),
// whenever it committed: a restart sends a task whose confirmation it holds in doubt again under
// the same delivery id, and that confirmation is then the row an earlier boot committed. A failed
// confirmation is dropped for the next tick to decide (taskConfirmed), and at INFRA's hourly wake
// no tick comes within the wait, so a planner whose confirmation failed waits on nothing the
// timer's retry could be paid by.
func (r *loadRig) launchesUnsettled() string {
	var tokens []string
	for _, key := range r.seed.completions {
		tokens = append(tokens, string(r.token(key, claim.RolePlanner)))
	}
	var midLaunch, unconfirmed, keys []string
	var recent int
	if err := r.pool.QueryRow(r.t.Context(), `with planner as (
			select t.n, t.token, 'task-confirmed:' || t.token || ':' || coalesce(d.delivery_id, c.generation::text) as event_id
			from unnest($2::text[]) with ordinality as t(token, n)
			left join claims c on c.token = t.token left join pending_task_deliveries d on d.claim_token = t.token),
		unconfirmed as (
			select * from planner where not exists (select 1 from processed_events p
				where p.source = 'supervise' and p.event_id = planner.event_id))
		select
		array(select c.token || ' ' || c.state::text from claims c where c.project = $1
			and (c.state in ('launching', 'shim_connected', 'registered') or (c.state = 'queued' and exists (
				select 1 from outbox o where o.issue = c.issue and lower(o.project) = c.project
				and o.kind = 'supervise' and o.payload->>'op' = 'start'
				and coalesce(nullif(o.payload->>'claim', ''), 'legion-' || lower(o.project) || '-' ||
					lower(o.issue) || '-' || (o.payload->>'role')) = c.token)))
			order by c.token),
		array(select token from unconfirmed order by n),
		array(select coalesce(event_id, token || ' (no claim)') from unconfirmed order by n),
		(select count(*) from processed_events where source = 'supervise' and event_id like 'task-confirmed:%'
			and processed_at > now() - interval '5 seconds')`,
		r.projectToken, tokens).Scan(&midLaunch, &unconfirmed, &keys, &recent); err != nil {
		r.t.Fatalf("read whether the launches settled: %v", err)
	}
	var why []string
	if len(midLaunch) > 0 {
		why = append(why, fmt.Sprintf("%d claim(s) mid-launch: %s", len(midLaunch), strings.Join(midLaunch, ", ")))
	}
	if !confirmationsSettled(unconfirmed, r.readLog().ConfirmFails, r.booted, time.Now()) {
		why = append(why, fmt.Sprintf("a planner's task confirmation neither committed nor failed since the last boot, or one failed in the last 5 s; not committed: [%s]",
			strings.Join(keys, ", ")))
	}
	if recent > 0 {
		why = append(why, fmt.Sprintf("%d task confirmation(s) committed in the last 5 s", recent))
	}
	return strings.Join(why, "; ")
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

// ---- c-coalesce ---------------------------------------------------------------------------------

// loadCoalesceReport is what c-coalesce's run read of one arm.
type loadCoalesceReport struct {
	loadRun
	Burst       loadBurst    `json:"burst"`
	Listed      []loadListed `json:"listed"`
	SeriesStart time.Time    `json:"seriesStart"`
	SeriesEnd   time.Time    `json:"seriesEnd"`
	Passes      []loadPass   `json:"passes"`
}

// TestAdmissionPassLoadCoalesce drives c-coalesce: the burst of 50 events across every branch of
// the Dispatch path (15 roots of the line, 15 slot holders, 5 unrecorded issues out of todo, 10
// unrecorded unlabelled issues in todo with a slot free, 5 new labelled roots), the listed facts in
// their order, and 10 minutes of Dispatch events at 1/s by the mix's class shares.
//
//nolint:paralleltest // it owns the one PostgreSQL, nats-server and tmux server the script started for this arm.
func TestAdmissionPassLoadCoalesce(t *testing.T) {
	r, run := newRun(t, func(scale float64) loadShape { return infraShape(scale, 1) })
	mix := loadMixOf(t)
	report := loadCoalesceReport{}
	r.step("burst", func() {
		report.Burst = r.burst(map[loadClass]int{classLine: 15, classHolder: 15, classOutOfTodo: 5, classTodoUnlabelled: 10, classNewRoot: 5}, 2*time.Second)
	})
	r.step("settle", func() { time.Sleep(loadSettle) })
	r.step("listed-facts", func() { report.Listed = r.driveListed() })
	r.step("series", func() {
		window := cmp.Or(r.in.window, 10*time.Minute)
		r.resetRates()
		report.SeriesStart = time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), window)
		pace(ctx, r.in.dispatchRate, func(int) { r.publishIssue(r.drawIssue(r.drawClass(mix))) })
		cancel()
		report.SeriesEnd = time.Now()
		run.Rates = r.rates(window)[:1]
		time.Sleep(loadSettle)
	})
	log := r.readLog()
	report.Passes = log.Passes
	if handlers := dispatchStageHandlers(log.Stages, loadConsumers[0], loadDispatchFact, report.SeriesStart, report.SeriesEnd); len(handlers) > 0 {
		run.StageFacts, run.MedianHandler = len(handlers), medianDuration(handlers)
	}
	r.finish(run)
	report.loadRun = *run
	r.writeReport("c-coalesce", report)
}

// ---- c-same-decisions ---------------------------------------------------------------------------

// loadDump is the state c-same-decisions compares after a step: every issue's key, phase, status,
// tree, whether it holds a slot, its hold and its awaiting kind; the admission block of the state
// route with its times removed and its lists sorted; and the set of notices the daemon published
// to the project's controller role topic during the step (kind and issue), excluding other topics.
type loadDump struct {
	Issues    []string        `json:"issues"`
	Admission json.RawMessage `json:"admission"`
	Notices   []string        `json:"notices"`
}

// loadStepReport is one step of c-same-decisions: its name, when it began, when its dump began
// to be read, the dump, and what the step drove.
type loadStepReport struct {
	Name   string    `json:"name"`
	Began  time.Time `json:"began"`
	Dumped time.Time `json:"dumped"`
	Dump   loadDump  `json:"dump"`
	Note   string    `json:"note,omitempty"`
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
// for loadSettle and dumped: roots up to and above the cap, a P0 root at the bound, a catch-up
// hold and its release, a slot released, a queued root moved under a live tree and back 200 ms
// later, the planted failure of a pass, and a stop while a pass is owed, booted again with nothing
// published.
//
//nolint:paralleltest // it owns the one PostgreSQL, nats-server and tmux server the script started for this arm.
func TestAdmissionPassLoadSameDecisions(t *testing.T) {
	r, run := newRun(t, func(scale float64) loadShape { return infraShape(scale, 2) })
	report := loadSameDecisionsReport{}
	step := func(name string, drive func() string) {
		r.step(name, func() {
			began := time.Now()
			sent := r.notices.acceptedCount()
			note := drive()
			time.Sleep(loadSettle)
			dumped := time.Now()
			report.Steps = append(report.Steps, loadStepReport{Name: name, Began: began, Dumped: dumped, Dump: r.dump(sent), Note: note})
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
	// The stop must follow the event's commit at once, so the wait polls every 5 ms, for at most
	// the 2 minutes every other wait of an event gives it.
	if !testwait.Holds(2*time.Minute, 5*time.Millisecond, func() bool {
		var ok bool
		reading.Committed, ok = r.processedAt("dispatch", id)
		return ok
	}) {
		r.t.Fatalf("the slot holder's move to done (%s) was not applied within 2 minutes", id)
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
	if err := rows.Err(); err != nil {
		r.t.Fatalf("dump the issues: %v", err)
	}
	var state struct {
		Admission json.RawMessage `json:"admission"`
	}
	if err := json.Unmarshal(r.state(), &state); err != nil {
		r.t.Fatal(err)
	}
	d.Admission = timeless(state.Admission)
	set := map[string]bool{}
	for _, p := range r.notices.acceptedSince(sent) {
		if notice := noticeOf(p, r.projectToken); notice != "" {
			set[notice] = true
		}
	}
	d.Notices = slices.Sorted(maps.Keys(set))
	return d
}

// acceptedCount is how many publishes the listener took.
func (l *noticeListener) acceptedCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.accepted)
}

// acceptedSince is every publish the listener took after the first sent, oldest first.
func (l *noticeListener) acceptedSince(sent int) []listenerPublish {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.accepted[sent:])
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
// completions and their starts, and the live records refresher's medians from its temporary
// timing line, where the arm's tree writes it (a base through LOAD_BASE_PATCH).
type loadKeepsUpReport struct {
	loadRun
	Window         float64                 `json:"windowSeconds"`
	LoadStarted    time.Time               `json:"loadStarted"`
	Readings       [][]loadConsumerReading `json:"readings"`
	Completions    []loadCompletionTiming  `json:"completions"`
	Refreshes      int                     `json:"refreshes"`
	RefreshMedians map[string]float64      `json:"refreshMedians"`
	Passes         int                     `json:"passes"`
	OwedPasses     int                     `json:"owedPasses"`
}

// TestAdmissionPassLoadKeepsUp drives c-keeps-up: 30 minutes at R3's rates with the 20
// completions spread over the window, each consumer read every minute.
//
//nolint:paralleltest // it owns the one PostgreSQL, nats-server and tmux server the script started for this arm.
func TestAdmissionPassLoadKeepsUp(t *testing.T) {
	r, run := newRun(t, func(scale float64) loadShape { return infraShape(scale, 0) })
	mix := loadMixOf(t)
	report := loadKeepsUpReport{}
	var loadEnded time.Time
	r.step("load", func() {
		window := cmp.Or(r.in.window, 30*time.Minute)
		report.Window = window.Seconds()
		r.resetRates()
		report.LoadStarted = time.Now()
		report.Completions = r.load(window, mix, r.completionRoots(), time.Minute, func() { report.Readings = append(report.Readings, r.readConsumers()) })
		loadEnded = time.Now()
		report.Readings = append(report.Readings, r.readConsumers())
		run.Rates = r.rates(window)
	})
	log := r.readLog()
	if handlers := dispatchStageHandlers(log.Stages, loadConsumers[0], loadDispatchFact, report.LoadStarted, loadEnded); len(handlers) > 0 {
		run.StageFacts, run.MedianHandler = len(handlers), medianDuration(handlers)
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

// loadNineXReport is what c-keeps-up-9x read of the head: each minute's JetStream readings of the
// consumers and the daemon's minute lines, with the measured GitHub mix in loadRun.
type loadNineXReport struct {
	loadRun
	Window      float64                 `json:"windowSeconds"`
	LoadStarted time.Time               `json:"loadStarted"`
	Readings    [][]loadConsumerReading `json:"readings"`
	Minutes     []loadMinuteReading     `json:"minutes"`
}

// TestAdmissionPassLoadKeepsUp9x drives c-keeps-up-9x: 30 minutes of Dispatch events at 2/s,
// GitHub envelopes at nine times the measured rate in the measured mix, and listener wakes at
// 1.5/s, each consumer read every minute.
//
//nolint:paralleltest // this arm owns its PostgreSQL, JetStream and tmux server.
func TestAdmissionPassLoadKeepsUp9x(t *testing.T) {
	r, run := newRun(t, func(scale float64) loadShape { return infraShape(scale, 0) })
	report := loadNineXReport{}
	window := cmp.Or(r.in.window, 30*time.Minute)
	report.Window = window.Seconds()
	r.step("load", func() {
		r.resetRates()
		report.LoadStarted = time.Now()
		r.load(window, loadMixOf(t), nil, time.Minute, func() {
			report.Readings = append(report.Readings, r.jetStreamReadings())
		})
		report.Readings = append(report.Readings, r.jetStreamReadings())
		run.Rates = r.rates(window)
	})
	// The line of the window's last whole minute is written at that minute's end, which can come a
	// little after the window; a daemon that writes no minute line at all is not waited for.
	lastMinute := report.LoadStarted.Add(window).Truncate(time.Minute).Add(-time.Minute)
	log, _ := r.awaitLog(2*time.Minute, func(l loadLog) bool {
		return len(l.Minutes) == 0 || !l.Minutes[len(l.Minutes)-1].Minute.Before(lastMinute)
	})
	report.Minutes = log.Minutes
	r.finish(run)
	report.loadRun = *run
	r.writeReport("c-keeps-up-9x", report)
}

// headOnlyRefusal is why a head-only check's run is no measurement, or "": it names no measured
// GitHub mix, its window is not want, it is not at the Verification's run line (loadMeasuredShapeRefusal), or
// its stated GitHub rate is not factor times the mix's (loadMixRateRefusal).
func headOnlyRefusal(check string, run loadRun, window float64, want time.Duration, factor float64) string {
	if run.GitHubMix == nil {
		return "no measured GitHub mix"
	}
	if window != want.Seconds() {
		return fmt.Sprintf("%s requires a %s load", check, want)
	}
	if why := loadMeasuredShapeRefusal(run.Scale, run.LiveIssuesSleep, run.PassReadSleep); why != "" {
		return why
	}
	for _, rate := range run.Rates {
		if rate.Kind == "github" {
			return loadMixRateRefusal(rate.Stated, run.GitHubMix.Rate, factor)
		}
	}
	return "the run recorded no GitHub rate"
}

func judgeKeepsUp9x(t *testing.T, dir string) []loadResult {
	report, ok := readReport[loadNineXReport](t, dir, "head", "c-keeps-up-9x")
	if !ok {
		return nil
	}
	var readings []loadPendingReading
	var summary []string
	for _, minute := range report.Readings {
		for _, sample := range minute {
			readings = append(readings, loadPendingReading{At: sample.At, Consumer: sample.Consumer, Pending: sample.Pending, Age: sample.NextAge, Error: sample.Error})
		}
	}
	if len(report.Readings) > 0 {
		for _, sample := range report.Readings[len(report.Readings)-1] {
			summary = append(summary, fmt.Sprintf("%s age=%.3fs pending=%d error=%q", sample.Consumer, sample.NextAge, sample.Pending, sample.Error))
		}
	}
	outcome, reason := judgeNineX(report.LoadStarted, report.LoadStarted.Add(time.Duration(report.Window*float64(time.Second))), report.Minutes, readings, loadConsumers)
	if why := notRun(report.loadRun); why != "" {
		outcome, reason = "not-run", why+"; "+reason
	}
	if why := headOnlyRefusal("c-keeps-up-9x", report.loadRun, report.Window, 30*time.Minute, 9); why != "" {
		outcome, reason = "not-run", why+"; "+reason
	}
	return []loadResult{{"c-keeps-up-9x", "head", outcome, reason + "; JetStream at the end: " + strings.Join(summary, ", ")}}
}

type loadHotTreeReport struct {
	loadRun
	Window     float64             `json:"windowSeconds"`
	BurstStart time.Time           `json:"burstStart"`
	BurstEnd   time.Time           `json:"burstEnd"`
	HotTree    string              `json:"hotTree"`
	Events     []loadObservedEvent `json:"events"`
	AckPatch   string              `json:"ackPatch"`
	// StoppedAtBurstEnd is the stop-before-drain control (loadHotTreeStopEnv): the daemon stopped
	// at the burst's end with no drain wait.
	StoppedAtBurstEnd bool `json:"stoppedAtBurstEnd"`
}

//nolint:paralleltest // this arm owns its PostgreSQL, JetStream and tmux server.
func TestAdmissionPassLoadHotTree(t *testing.T) {
	r, run := newRun(t, func(scale float64) loadShape { return infraShape(scale, 0) })
	window := cmp.Or(r.in.window, 20*time.Minute)
	hot := r.issue(r.seed.holders[0])
	if hot == nil || hot.pr == 0 {
		t.Fatal("the first seeded tree has no pull request")
	}
	stop := os.Getenv(loadHotTreeStopEnv) == "burst-end"
	report := loadHotTreeReport{Window: window.Seconds(), HotTree: hot.tree, AckPatch: os.Getenv(loadAckPatchEnv), StoppedAtBurstEnd: stop}
	r.step("load", func() {
		r.resetRates()
		start := time.Now()
		report.BurstStart = start.Add(5 * time.Minute)
		report.BurstEnd = report.BurstStart.Add(time.Minute)
		// The burst's start, for a control's scratch commit to gate its hold on
		// (loadBurstStartDaemonEnv): written before the burst begins.
		if err := os.WriteFile(r.loadBurstStartFile(), []byte(report.BurstStart.UTC().Format(time.RFC3339Nano)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r.observer = &loadEventObserver{}
		ctx, cancel := context.WithCancel(t.Context())
		observed := make(chan struct{})
		go func() { defer close(observed); r.observeEvents(ctx) }()
		burstDone := make(chan struct{})
		go func() {
			defer close(burstDone)
			for n := range 1000 {
				due := report.BurstStart.Add(time.Duration(n) * time.Minute / 1000)
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Until(due)):
				}
				r.publishChecksID(hot, n+1, fmt.Sprintf("hot-%d", n), "hot")
			}
		}()
		loaded := window
		if stop {
			// The control's publishers stop with the burst, and the daemon stops at once after:
			// no drain wait, so whatever the burst left unfinished stays unfinished.
			loaded = report.BurstEnd.Sub(start)
		}
		r.load(loaded, loadMixOf(t), nil, time.Minute, nil)
		if stop {
			<-burstDone
			r.stop()
		} else {
			// The run ends when every envelope published by the window's end has completed, or
			// loadHotTreeDrain after it: an envelope published in the window's last second has had
			// no time to complete, and one still without a completion then counts as a failure.
			testwait.Holds(loadHotTreeDrain, 100*time.Millisecond, func() bool { return r.observer.unfinished() == 0 })
		}
		cancel()
		<-burstDone
		<-observed
		r.observeEventPoll(t.Context())
		r.recordProcessedAt(t.Context())
		report.Events = r.observer.snapshot()
		run.Rates = r.rates(loaded)
	})
	r.finish(run)
	report.loadRun = *run
	r.writeReport("c-hot-tree", report)
}

func judgeHotTree(t *testing.T, dir string) []loadResult {
	report, ok := readReport[loadHotTreeReport](t, dir, "head", "c-hot-tree")
	if !ok {
		return nil
	}
	failures, pooled := hotTreeFailures(report.Events, report.HotTree, report.BurstStart, report.BurstEnd)
	hot := 0
	for _, event := range report.Events {
		if strings.HasPrefix(event.ID, "hot-") {
			hot++
		}
	}
	if hot != 1000 {
		failures = append(failures, fmt.Sprintf("published %d of 1000 hot events", hot))
	}
	outcome, reason := "pass", fmt.Sprintf("%d events observed, %d hot", len(report.Events), hot)
	if len(failures) != 0 {
		outcome, reason = "fail", strings.Join(failures, "; ")
	}
	reason += "; context: " + pooled
	if report.StoppedAtBurstEnd {
		reason += "; the stop-before-drain control: the daemon stopped at the burst's end"
	}
	if why := notRun(report.loadRun); why != "" {
		outcome, reason = "not-run", why+"; "+reason
	}
	if why := headOnlyRefusal("c-hot-tree", report.loadRun, report.Window, 20*time.Minute, 1); why != "" {
		outcome, reason = "not-run", why+"; "+reason
	}
	return []loadResult{{"c-hot-tree", "head", outcome, reason}}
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

// ---- the judge ----------------------------------------------------------------------------------

// loadResult is one RESULT line.
type loadResult struct {
	check, arm, outcome, reason string
}

// loadReadBackNote ends every RESULT line: the board answers the daemon's read-back of each
// Dispatch event in the driver's process (startBoard), so no run measures Dispatch's API time for
// that read, which the daemon takes before the fact's transaction, outside the fact lock.
const loadReadBackNote = "read-back: in-process stand-in, Dispatch API time not measured"

func (l loadResult) String() string {
	return fmt.Sprintf("RESULT %s %s %s %s; %s", l.check, l.arm, l.outcome, l.reason, loadReadBackNote)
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

// TestAdmissionPassLoadJudge reads the reports under ADMISSION_LOAD_REPORTS (base/ and head/) and
// prints one RESULT line per check and arm, then the VERDICT: pass where every check run passed at
// the head and every base control failed as its negative control says; not-run where a check
// could not be judged (a rate under 95%, a rank fallback, a Dispatch event the daemon dropped as
// not stored, a base that kept up); fail otherwise.
//
//nolint:paralleltest // it prints the run's RESULT lines and VERDICT in one order, after both arms ran.
func TestAdmissionPassLoadJudge(t *testing.T) {
	dir := os.Getenv(loadReportsEnv)
	if dir == "" {
		t.Skipf("%s is unset; scripts/e2e/admission-pass-load.sh runs the judge over both arms' reports", loadReportsEnv)
	}
	var results []loadResult
	results = append(results, judgeSmoke(t, dir)...)
	results = append(results, judgeCoalesce(t, dir)...)
	results = append(results, judgeSameDecisions(t, dir)...)
	results = append(results, judgeKeepsUp(t, dir)...)
	results = append(results, judgeKeepsUp9x(t, dir)...)
	results = append(results, judgeHotTree(t, dir)...)
	keepsUpBase, haveKeepsUpBase := readReport[loadRun](t, dir, "base", "c-keeps-up")
	var keepsUpRef *loadRun
	if haveKeepsUpBase && keepsUpBase.StageFacts > 0 {
		keepsUpRef = &keepsUpBase
	}
	for _, check := range strings.Fields(os.Getenv("ADMISSION_LOAD_CHECKS")) {
		base, haveBase := readReport[loadRun](t, dir, "base", check)
		head, haveHead := readReport[loadRun](t, dir, "head", check)
		arms := []string{"base", "head"}
		if check == "c-keeps-up-9x" || check == "c-hot-tree" {
			arms = []string{"head"}
		}
		for _, arm := range arms {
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
			case base.LiveIssuesSleep != head.LiveIssuesSleep || base.PassReadSleep != head.PassReadSleep || base.SleepPatch != head.SleepPatch:
				reason = "the arms ran different sleeps Y or X, or different patches of them"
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
		// Each result names the model it was read under, as the plan asks, and an arm whose
		// daemon dropped Dispatch events as not stored is not run, whatever its rule read.
		var baseRun *loadRun
		if haveBase {
			baseRun = &base
		}
		for n := range results {
			var run *loadRun
			switch {
			case results[n].check != check:
				continue
			case results[n].arm == "base" && haveBase:
				run = baseRun
			case results[n].arm == "head" && haveHead:
				run = &head
			default:
				continue
			}
			results[n].outcome, results[n].reason = notStoredResult(results[n].outcome, results[n].reason, run.NotStored)
			results[n].reason += "; " + modelOf(*run, baseRun, keepsUpRef)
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
	for _, check := range strings.Fields(os.Getenv("ADMISSION_LOAD_CHECKS")) {
		for _, arm := range []string{"base", "head"} {
			if run, ok := readReport[loadRun](t, dir, arm, check); ok {
				printTurns(check+" "+arm, run)
				printRanks(check+" "+arm, run)
			}
		}
	}
	fmt.Printf("VERDICT %s\n", verdict)
}

// printTurns prints a TURNS line naming how many facts of run held the fact turn longer than the
// turn patch's threshold, and one for each of the ten that held it longest.
func printTurns(what string, run loadRun) {
	fmt.Printf("TURNS %s %d fact(s) held the turn over %gs (turn patch %s)\n", what, run.TurnHolds, run.TurnHoldLong, run.TurnPatch)
	for n, hold := range run.LongestTurnHolds {
		fmt.Printf("TURNS %s #%d %s\n", what, n+1, hold)
	}
}

// printRanks prints a RANKS line naming how many asks the rank reader of run took and how each
// read ended, with the median and longest time from an ask's commit to the apply of the first
// taken read at or after it (askGaps), and one line for each of the five that waited longest.
func printRanks(what string, run loadRun) {
	taken, answered := 0, 0
	for _, r := range run.RankReads {
		switch {
		case r.Taken:
			taken++
		case r.Answered:
			answered++
		}
	}
	gaps := askGaps(run.RankReads)
	waits := ""
	if len(gaps) > 0 {
		sorted := make([]time.Duration, len(gaps))
		for n, g := range gaps {
			sorted[n] = g.Gap()
		}
		slices.Sort(sorted)
		waits = fmt.Sprintf("; ask to its taken read: median %.3fs, longest %.3fs", sorted[len(sorted)/2].Seconds(), sorted[len(sorted)-1].Seconds())
	}
	fmt.Printf("RANKS %s %d read(s): %d taken, %d answers not taken, %d unread%s (rank patch %s)\n", what, len(run.RankReads), taken, answered,
		len(run.RankReads)-taken-answered, waits, run.RankPatch)
	for n, g := range longestAskGaps(gaps, 5) {
		fmt.Printf("RANKS %s #%d %.3fs: %s; taken by %s\n", what, n+1, g.Gap().Seconds(), g.Read, g.Taken)
	}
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
// completions answered with their next start queued, the rates, the rank route, the consumer read
// unavailable, and, on the head, the owed pass, the listed facts' own passes, and the planted
// failure's line and retry. It counts the refresh timing lines and needs none, since a tree
// without the temporary instrumentation writes none.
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
		need(report.Failure.Ended > 0, "a backend ended by the planted failure")
		need(report.Failure.Applied, "the failed event applied in the end")
		need(report.TurnPatch == "none" || report.TurnHolds > 0, "a turn holder line")
		need(report.RankPatch == "none" || len(report.RankReads) > 0, "a rank read line")
		if arm == "head" {
			need(report.OwedPasses > 0, "an owed pass")
			for _, l := range report.Listed {
				own := false
				for _, p := range l.Passes {
					own = own || !p.Owed
				}
				need(own, "a pass of "+l.Fact)
			}
			if why := plantedRetryBroken(report.Failure); why != "" {
				need(false, why)
			}
			took := false
			for _, c := range report.CompletionLines {
				took = took || c.HasTook && c.HasStarted && c.Started != ""
			}
			need(took, "a completion line with took and started")
		}
		reason := fmt.Sprintf("boots=%d launched=%d passes=%d owed=%d completions=%d live-reads=%d refresh=%d", report.Boots, report.Launched,
			sumValues(report.Passes), report.OwedPasses, len(report.Completions), report.LiveReads.Calls, report.RefreshLines)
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

// modelOf names the rig's model of production's pass that run was read under: its round-trip
// delay, Y inside each live records read, X inside each pass's read and the patch that adds both,
// the turn and rank patches the run ran with, and the base's commit and median handler stage for
// record-writing Dispatch facts at X, from base's own report where it has stage lines, else from
// c-keeps-up's base report where present.
func modelOf(run loadRun, base, keepsUpBase *loadRun) string {
	compared := "no base report"
	if base != nil {
		switch {
		case base.StageFacts > 0:
			compared = fmt.Sprintf("base %.12s median handler %.3fs (%d facts)", base.Commit, base.MedianHandler, base.StageFacts)
		case keepsUpBase != nil && keepsUpBase.StageFacts > 0:
			compared = fmt.Sprintf("base %.12s median handler %.3fs (c-keeps-up: %d facts)", base.Commit, keepsUpBase.MedianHandler, keepsUpBase.StageFacts)
		default:
			compared = fmt.Sprintf("base %.12s median handler none (0 stage facts)", base.Commit)
		}
	}
	return fmt.Sprintf("model: delay %dms, Y %gs, X %gs (sleep patch %s), turn patch %s, rank patch %s, %s", run.DelayMs, run.LiveIssuesSleep,
		run.PassReadSleep, run.SleepPatch, run.TurnPatch, run.RankPatch, compared)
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
		if base.Burst.LastApplied.IsZero() {
			outcome, reason = "not-run", "the control requires the burst's events all applied, and they were not within 10 minutes"
		}
		if ticks := ticksWithin(base.Ticks, base.Burst.FirstPublish, base.Burst.LastApplied); len(ticks) > 0 {
			outcome, reason = "not-run", "a controller tick fell in the burst: "+strings.Join(ticks, ", ")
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
	if head.Burst.LastApplied.IsZero() {
		failed = append(failed, "the burst's events were not all applied within 10 minutes, so no pass of the burst can be read")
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
	reason := fmt.Sprintf("no Dispatch issue pass in the burst, %d timed passes before the series, the rest kept over %d owed passes, %d listed facts in their own passes",
		owedAfter, countOwed(head.Passes, head.SeriesStart, head.SeriesEnd), len(head.Listed))
	if len(failed) > 0 {
		outcome, reason = "fail", strings.Join(failed, "; ")
	}
	if why := notRun(head.loadRun); why != "" {
		outcome, reason = "not-run", why
	}
	if ticks := ticksWithin(head.Ticks, head.Burst.FirstPublish, head.Burst.LastApplied); len(ticks) > 0 {
		outcome, reason = "not-run", "a controller tick fell in the burst: "+strings.Join(ticks, ", ")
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

// restViolations is each owed pass of passes beginning in [from, to) that began sooner than R1's
// floor, max(2 s, the last pass's duration), after the last pass of any kind before it ended. The
// daemon's rest is longer (twice the summed passes of its cycle, never less than 2 s), so a rest
// it keeps always holds the floor this checks.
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
			// The rank reads around each arm's dump: the ask, the read and its outcome.
			failed = append(failed, fmt.Sprintf("%s: %s; at the head's dump (%s) %s; at the base's dump (%s) %s", step.Name, diff,
				step.Dumped.UTC().Format(time.RFC3339Nano), rankReadingAt(head.RankReads, step.Dumped),
				base.Steps[n].Dumped.UTC().Format(time.RFC3339Nano), rankReadingAt(base.RankReads, base.Steps[n].Dumped)))
		}
	}
	switch {
	case !head.Restart.OwedAtStop:
		failed = append(failed, "the restart's pass was not owed at the stop")
	case !head.Restart.Admitted:
		failed = append(failed, "after the restart "+head.Restart.Root+" was not admitted")
	case head.Restart.AdmittedBy == nil || (head.Restart.AdmittedBy.Fact != loadListedFacts[3] && head.Restart.AdmittedBy.Fact != loadListedFacts[4]):
		failed = append(failed, fmt.Sprintf("after the restart %s was admitted by %s, not by the boot's pass or the rank read it asks for", head.Restart.Root, factOf(head.Restart.AdmittedBy)))
	}
	if why := plantedRetryBroken(head.Failure); why != "" {
		failed = append(failed, why)
	}
	outcome, reason := "pass", fmt.Sprintf("%d steps' dumps equal the base's; the planted failure retried by the timer's owed pass %.3fs after it, the rest the timer kept, after a planted read of %.3fs (attempts before: %d); after the restart %s admitted by %s",
		len(head.Steps), head.Failure.Rest, head.Failure.FailedRead, len(head.Failure.Attempts), head.Restart.Root, factOf(head.Restart.AdmittedBy))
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

// plantedRetryBroken is what of R2's retry the head's planted failure f does not show, "" where it
// shows all of it: the owed pass's failure line, and the timer's own owed pass that paid the owe
// the failure left, beginning at least max(2 s, the failed pass's read) after the failure. Where a
// listed fact's own pass paid the owe first in every attempt, it names each. The timer counts a
// failed apply of the owed pass in its rest's cycle, by the time from just before the apply to its
// return, as it counts a committed pass, and applies again once the rest from the failure has
// passed: twice the cycle's work, the failed apply's among it, and never less than 2 s
// (wakeForOwedPasses, owedPassTimer.failedApply; an apply whose commit's outcome the store could not
// say is counted once it settles instead). The planted read runs inside that failed apply, so a
// retry that keeps the timer's rest begins past this floor; the message names both the rest the
// timer kept and the planted read's duration.
func plantedRetryBroken(f loadPlantedFailure) string {
	switch {
	case len(f.Failures) == 0:
		return "the planted failure wrote no failure line of the owed pass"
	case f.Retry == nil:
		return "no attempt of the planted failure showed the timer's retry: " + strings.Join(f.Attempts, "; ")
	case !f.Retry.Owed || f.Retry.Fact != loadOwedFact:
		return fmt.Sprintf("the planted failure's owe was paid by %s, not by the timer's owed pass", f.Retry.Fact)
	case f.Rest < max(2, f.FailedRead):
		return fmt.Sprintf("the planted failure's owed retry began %.3fs after the failure (the rest the timer kept), inside max(2 s, the planted read's %.3fs)", f.Rest, f.FailedRead)
	}
	return ""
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
		return admissionDiff(base.Admission, head.Admission)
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
			baseControl = keepsUpControlFailed(report.Readings)
		} else if !baseControl {
			outcome, reason = "not-run", "the base did not show Dispatch or wake lag above 60 s with growing pending; "+reason
		}
		if why := notRun(report.loadRun); why != "" {
			outcome, reason = "not-run", why
		}
		if report.Window != (30 * time.Minute).Seconds() {
			outcome, reason = "not-run", "c-keeps-up requires a 30-minute load"
		}
		windowEnd := report.LoadStarted.Add(time.Duration(report.Window * float64(time.Second)))
		if ticks := ticksWithin(report.Ticks, report.LoadStarted, windowEnd); len(ticks) > 0 {
			outcome, reason = "not-run", "a controller tick fell in the load window: "+strings.Join(ticks, ", ")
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
// latency or missing data, over each minute's consumer readings: Dispatch or wake must grow
// pending and exceed 60 s of lag.
func keepsUpControlFailed(readings [][]loadConsumerReading) bool {
	for _, name := range []string{loadConsumers[0], loadConsumers[2]} {
		var first, last *loadConsumerReading
		worst := 0.0
		for _, minute := range readings {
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
