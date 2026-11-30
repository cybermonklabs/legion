package admit

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The project's one deadline of admission by signals (S5): its write (commitDeadline, whose doc
// states every rule of the deadline, its timer and the pause), the check of a firing
// (deadlineRuns, deadlineFires) and the timer (DeadlineTimer).

// SignalHeldStartLine is the line of each start a signal held at a pass (S4), once its fact
// commits: the issue, the signal and part (store.SignalPart), its value and its limit.
const SignalHeldStartLine = "admission: a signal held a start"

// UseLiveSignals builds the daemon's live signals of admission's project, their switch and limits
// read from settings and reporting the first plugin contract whose host reports its model
// requests, and registers them in one call: their reader as the pass's gate (UseSignals), and
// them for what admission keeps beside each pass: the record of changes of what the pass
// computed of each series (writeSignalChanges), whose newest entries the series-moved pass rule
// for a report of model requests and a turn edge reads (signalsMoved), and the project's one
// deadline, which commitDeadline writes and hands to arm (commitDeadline states when). It answers
// the live signals, which the state reads (LiveSignals.State). Registering both at once is what
// keeps a pass from keeping the live signals of a reading its gate never read (afterSignalPass).
// It is a setter rather than a parameter of New for the reason UseExperiments is.
func (a *Admission) UseLiveSignals(settings SignalSettings, reporting int, arm func(record.SignalDeadline)) *LiveSignals {
	live := &LiveSignals{admission: a, settings: settings, reporting: reporting}
	a.UseSignals(live.Read)
	a.live, a.armDeadline = live, arm
	return live
}

// nextDeadline is the deadline committed after a fact whose pass computed due (set false for none)
// over committed, and whether it changed: the same where it stands as computed, and otherwise the
// computed one under a fence one higher, which no firing of an earlier deadline names. due is
// taken at the moment the deadline is kept at (signals.DeadlineAt) before it is compared, written
// or armed (commitDeadline says why).
func nextDeadline(committed record.SignalDeadline, due time.Time, set bool) (record.SignalDeadline, bool) {
	next := record.SignalDeadline{Set: set, Fence: committed.Fence + 1}
	if set {
		next.Due = signals.DeadlineAt(due)
	}
	if committed.Set == next.Set && committed.Due.Equal(next.Due) {
		return committed, false
	}
	return next, true
}

// deadlineFires says whether firing, a timer's intake.SignalDeadline, is the committed deadline's
// and due at now (its fence and moment are the committed ones, and now is at or after it), and
// whether it is the committed deadline's and early; commitDeadline states what each runs.
func deadlineFires(committed record.SignalDeadline, firing intake.SignalDeadline, now time.Time) (fires, early bool) {
	if !committed.Set || committed.Fence != firing.Fence || !committed.Due.Equal(firing.At) {
		return false, false
	}
	if now.Before(firing.At) {
		return false, true
	}
	return true, false
}

// deadlineRuns says whether fact, a firing of the deadline, runs its pass (deadlineFires) where
// the daemon keeps the deadline (UseLiveSignals), and whether it is early. Where admission keeps
// none, every firing runs its pass, as a replay's would.
func (a *Admission) deadlineRuns(ctx context.Context, tx pgx.Tx, fact intake.SignalDeadline) (runs, early bool, err error) {
	if a.live == nil {
		return true, false, nil
	}
	committed, err := a.store.SignalDeadline(ctx, tx, a.project)
	if err != nil {
		return false, false, err
	}
	runs, early = deadlineFires(committed, fact, a.now())
	if !runs {
		a.log.Info("admission: a firing of the signal deadline is not the committed one or not due, and runs no pass",
			"at", fact.At, "fence", fact.Fence, "committed", committed.Due, "committedFence", committed.Fence, "early", early)
	}
	return runs, early, nil
}

// commitDeadline writes the project's one deadline of admission by signals (S5). Its doc is the
// one statement of the rules of the deadline, its timer and the pause; every other comment points
// here.
//
// The deadline is the moment the earliest series with a limit would next cross it with no new
// event, computed from the inputs as the fact leaves them (reading, LiveReading.Deadline), and
// none while admission by signals is off. It is computed at each pass of a project not paused
// (afterSignalPass) and, while admission by signals is on, at each report of model requests and
// turn edge of such a project that runs no pass (signalFactMoved). commitDeadline writes it in the
// fact's transaction where it differs from the committed one, under a fence one higher
// (nextDeadline), which no firing of an earlier deadline names. A rule turned off leaves none from
// the next pass of a project not paused.
//
// Each writer judges at one moment, reading.At: a pass at the moment its gate read the signals
// (gateFor), at which it judged the line, and a writer that runs no pass at the moment of its own
// read of them. Whether the committed deadline is due is judged at it, and so is the next
// deadline, computed from the inputs as the fact leaves them, the pass's grants and releases
// among them. A pass whose gate read the signals before a crossing judged nothing of that
// crossing, though the pass may end after it, as where a kill's hour ends while the pass runs.
// Judged at its end, the pass would find the deadline due and write over it, or compute the next
// crossing past a second one that fell while it ran, and the firing of the crossing it never
// judged would be stale, running no pass. Judged at its gate's moment, it computes that crossing
// again, which stands for its firing. The firing's own pass reads its gate at the later of the
// admission's clock and the deadline's moment: the firing was found due at the clock
// (deadlineRuns), and a wall clock stepped back across the moment before the gate's read would
// judge the crossing as not yet come, hold the crossing's start and compute the same deadline
// again, which arms nothing, so the start would wait for the next event.
//
// A committed deadline that is set and due at its writer's moment stands, at its moment and under
// its fence, unless its writer may start an issue below P0 that takes a slot (signals.KeepsDue,
// with startsBelowP0: the pass's own, which promoteHolds computes, and false for a writer that
// runs no pass). The firing's own pass and every event's pass may, and write over it. A tick's
// pass while admission by signals is on, which starts no issue below P0 that takes a slot
// (signals.Decide), and a report or a turn edge that runs no pass leave it, and the firing they
// leave it to is applied after them under the fact lock by the timer's worker. The crossing's pass
// is the firing's, which runs the crossing's start. Computed again at such a writer once the
// crossing has passed, as where a kill has left its hour, the deadline would differ from the
// committed one, be written under a fence one higher and leave the firing stale, running no pass,
// and the issue the crossing lets start would wait for the next event. A pass that may start such
// an issue runs that start itself, and computes the next deadline. A deadline not yet due is
// computed again by every writer. A replay of a recorded window keeps its deadline by the same
// rule (replay's recomputeDeadline).
//
// The deadline is compared, written and armed at its moment rounded up to the microsecond
// (signals.DeadlineAt, in nextDeadline; the replay keeps its deadline at the same moment), the
// precision of signal_deadlines.due, whose write drops what lies below it. A crossing can fall
// between two microseconds, as one of the queue's wait under a limit of ten or more decimal digits
// of hours does (signals.QueueNext). Kept unrounded, its firing would name a moment other than the
// one committed, and so be stale and run no pass, and each pass would find the committed moment
// other than the one it computed and raise the fence again. It is rounded up rather than down, so
// the firing comes at or after the crossing, and its pass judges the crossing as passed.
//
// No pass of a paused project writes the deadline, since such a pass returns at the pause before
// it judges the line (promoteHolds), and a report or a turn edge of a paused project writes nothing
// (signalFactMoved). A firing while the project is paused is spent with no start, the deadline
// it fired for still committed, and the resume's own pass (intake.ProjectResumed) computes the
// deadline again. That pass runs a crossing that came while the project was paused, as no firing
// will; so would any later event's pass, but none is sure to come, so the daemon tries the
// resume's pass again until it lands (daemon's applyResumePass).
//
// The timer (DeadlineTimer) is armed for the deadline written once the fact commits
// (store.OnCommit, with the arm UseLiveSignals registered), so a fact rolled back neither writes
// nor arms anything. The daemon arms it again at each boot for the deadline the store holds, the
// read tried again until it succeeds (daemon's runSignalDeadline), and again for the same deadline
// at a firing that comes early (intake.Result.Unspent). Nothing arms it on a period. Its firing is
// intake.SignalDeadline, carrying the deadline's moment and fence, and runs its pass, a
// deadline's (signals.PassDeadline), only where its fence and moment are the committed deadline's
// and it is due (deadlineFires): a firing of another fence or moment is stale and runs no pass, and
// one before its moment is early and runs none.
func (a *Admission) commitDeadline(ctx context.Context, tx pgx.Tx, reading LiveReading, startsBelowP0 bool) error {
	committed, err := a.store.SignalDeadline(ctx, tx, a.project)
	if err != nil {
		return err
	}
	if signals.KeepsDue(committed.Due, committed.Set, reading.At, startsBelowP0) {
		return nil
	}
	crossing, due := reading.Deadline()
	next, changed := nextDeadline(committed, crossing.At, due)
	if !changed {
		return nil
	}
	if err := a.store.PutSignalDeadline(ctx, tx, a.project, next); err != nil {
		return err
	}
	arm := a.armDeadline
	store.OnCommit(ctx, func() {
		if arm != nil {
			arm(next)
		}
	})
	return nil
}

// signalFactMoved is the series-moved pass rule for a fact that keeps an input of a signal with no
// mark of its own (a report of model requests, a turn edge), input naming the series it moves
// (signals.Provider, signals.Idle) and readOff being what the fact reads of it while admission by
// signals is off, nil for nothing. While admission by signals is on, it reads the live signals at
// the admission's clock and keeps the mark that runs the pass (record.NoteSignalsMoved) only where
// they moved against the last committed pass, the record's newest entries of each series
// (signalsMoved). Where none moved it runs no pass, and hands the reading to commitDeadline as a
// writer that runs none (startsBelowP0 false), at the moment it read; commitDeadline states what
// that writer writes. Where admission keeps no live signals, it keeps nothing. While the project is
// paused it keeps no mark, reads no series and hands nothing to commitDeadline, whether admission
// by signals is on or off, since no pass of a paused project writes the newest entries it compares
// with, and the resume's own pass (intake.ProjectResumed) reads the series and writes them.
//
// While admission by signals is off, it reads the switch and, where readOff is not nil, the pause
// and what readOff reads at the admission's clock, no more than the one series the fact moves, and
// hands nothing to commitDeadline, since every hold is then 0. A report moves only the provider's
// headroom, whose value entry a pass writes only where it moves a slot or the hold changes, so it
// moves nothing the record keeps, hands in no read and reads no pause: every project starts with
// the rule off, and reports are the most frequent fact. A turn edge moves the idle share, whose
// value entry a pass writes while the rule is off too (passChanges), so it hands in the read of
// the idle share alone and runs the pass where that moved. A series that moved since the last pass
// by the clock alone is left to the next pass, as no entry is written because a clock reached a
// time.
func (a *Admission) signalFactMoved(ctx context.Context, tx pgx.Tx, input string, readOff func(at time.Time) (SeriesReading, error)) error {
	if a.live == nil {
		return nil
	}
	settings, err := a.live.signalSwitch(ctx, tx)
	if err != nil {
		return err
	}
	if !settings.On && readOff == nil {
		return nil
	}
	if _, paused, err := a.readStallFloor(ctx, tx); err != nil || paused {
		return err
	}
	at := a.now()
	var reading LiveReading
	if settings.On {
		if reading, _, err = a.live.readUnder(ctx, tx, settings, at, signals.MinuteBefore(at)); err != nil {
			return fmt.Errorf("read the signals at a fact that moves the %s series: %w", input, err)
		}
	} else {
		series, err := readOff(at)
		if err != nil {
			return err
		}
		reading = LiveReading{At: at, Series: []SeriesReading{series}}
	}
	newest, err := store.NewestSeriesEntriesTx(ctx, tx, a.project)
	if err != nil {
		return err
	}
	if signalsMoved(reading, newest) {
		record.NoteSignalsMoved(ctx)
		return nil
	}
	if !settings.On {
		return nil
	}
	return a.commitDeadline(ctx, tx, reading, false)
}

// afterSignalPass is what a pass that judged the line under gate keeps once it is done: the line
// of each start a signal held (S4), and, where admission keeps the live signals, the record of
// changes of what the pass computed from the reading its gate read (writeSignalChanges), and the
// reading of the inputs as the pass left them, its grants and releases among them, at the moment
// its gate read the signals (gate.snapshot.At; a reading of that moment alone where the gate does
// not decide by signals), which it hands to commitDeadline with startsBelowP0, whether the pass may
// start an issue below P0 (promoteHolds); commitDeadline states what it writes.
func (a *Admission) afterSignalPass(ctx context.Context, tx pgx.Tx, gate passGate, startsBelowP0 bool, moves *passMoves) error {
	a.logSignalHolds(ctx, gate, moves)
	if a.live == nil {
		return nil
	}
	read, ok := passReadingOf(ctx)
	if !ok {
		return fmt.Errorf("the %s pass keeps the live signals, and its gate read none of them: a reader registered after them (UseSignals) replaced theirs (UseLiveSignals)", gate.kind)
	}
	if err := a.writeSignalChanges(ctx, tx, read, len(moves.given) > 0 || len(moves.taken) > 0); err != nil {
		return err
	}
	at := gate.snapshot.At
	reading := LiveReading{At: at}
	if gate.bySignals {
		var err error
		if reading, err = a.live.Reading(ctx, tx, at); err != nil {
			return fmt.Errorf("read the signals after the %s pass: %w", gate.kind, err)
		}
	}
	return a.commitDeadline(ctx, tx, reading, startsBelowP0)
}

// logSignalHolds writes, once the fact commits, one line for each series that held each start the
// pass's last round passed over for a signal (record.PassedSignal): the issue, the signal and its
// part, its value and its limit (Snapshot.Holding).
func (a *Admission) logSignalHolds(ctx context.Context, gate passGate, moves *passMoves) {
	if !gate.bySignals {
		return
	}
	for _, passed := range moves.passed {
		if passed.Reason != record.PassedSignal {
			continue
		}
		for _, name := range gate.snapshot.Holding() {
			reading := gate.snapshot.Readings[name]
			signal, part := store.SignalPart(name)
			a.logOnCommit(ctx, SignalHeldStartLine, "issue", passed.Issue, "signal", signal, "part", partOrNone(part),
				"value", reading.Value.Value, "limit", *reading.Limit, "kind", gate.kind)
		}
	}
}

// DeadlineTimer is a project's one timer of its deadline of admission by signals: one replaceable
// one-shot timer, armed for a deadline (Arm) and firing fire at its moment, which the daemon's
// runtime builds and stops at its shutdown (Stop); commitDeadline states when it is armed. A
// deadline of a fence below the one armed is a stale callback and replaces nothing.
type DeadlineTimer struct {
	clock deadlineClock
	fire  func(record.SignalDeadline)

	mu      sync.Mutex
	armed   record.SignalDeadline
	timer   clock.Timer
	stopped bool
}

// deadlineClock is the narrowing of clock.Clock a DeadlineTimer reads and waits on, so the real
// clock and a test's clocktest.Fake both fit it.
type deadlineClock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) clock.Timer
}

// NewDeadlineTimer is a timer that fires fire at each deadline it is armed for, on the wall clock.
// It calls fire with the timer's lock held (Arm), so fire must neither wait nor call the timer.
func NewDeadlineTimer(fire func(record.SignalDeadline)) *DeadlineTimer {
	return newDeadlineTimer(clock.Real(), fire)
}

// newDeadlineTimer is NewDeadlineTimer on c, which a test moves.
func newDeadlineTimer(c deadlineClock, fire func(record.SignalDeadline)) *DeadlineTimer {
	return &DeadlineTimer{clock: c, fire: fire}
}

// Arm replaces the timer with one for deadline, or with none where deadline is unset. A deadline
// whose fence is below the one armed is stale and changes nothing, and nothing is armed after
// Stop. The same deadline armed again fires again.
func (t *DeadlineTimer) Arm(deadline record.SignalDeadline) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped || deadline.Fence < t.armed.Fence {
		return
	}
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
	t.armed = deadline
	if !deadline.Set {
		return
	}
	t.timer = t.clock.AfterFunc(max(deadline.Due.Sub(t.clock.Now()), 0), func() {
		// The check that deadline is still the one armed and its firing are one step under t.mu,
		// so no Arm comes between them. Were it to, a newer deadline due at once would fire first
		// and this older one's firing, stale by then, would take its place in fire's one slot (the
		// daemon's signalDeadlineDue), leaving the newer deadline never fired. Holding t.mu across
		// fire deadlocks nothing, since fire never waits and never calls the timer
		// (NewDeadlineTimer).
		t.mu.Lock()
		defer t.mu.Unlock()
		if !t.stopped && t.armed == deadline {
			t.fire(deadline)
		}
	})
}

// Stop cancels the timer, and every deadline armed after it.
func (t *DeadlineTimer) Stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopped = true
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
}
