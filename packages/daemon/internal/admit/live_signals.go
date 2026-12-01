package admit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// SignalSettings is where the live signals read a project's switch of admission by signals and the
// limit of each series (S3), in the pass's own transaction, so a change a person made is in force
// from the next pass on.
type SignalSettings interface {
	SignalSwitch(ctx context.Context, tx pgx.Tx, project string) (SignalSwitch, error)
}

// SignalSwitch is a project's settings of admission by signals: whether it is on, and the limit of
// each series that has one, by its name of signals.Names(). A series with no limit holds nothing.
// stored is the store's settings it was read from (StoreSignalSettings), with who set each and
// why, which the state shows beside the reading without reading them again; zero for settings of
// another source.
type SignalSwitch struct {
	On     bool
	Limits map[string]float64
	stored store.SignalSettings
}

// StoreSignalSettings is the settings a person set (store.SignalSettingsTx), the daemon's own: a
// fresh project is off with no limit, and each change a person makes is in force from the pass of
// the fact it is applied as (intake.SignalSettingChanged).
type StoreSignalSettings struct{}

func (StoreSignalSettings) SignalSwitch(ctx context.Context, tx pgx.Tx, project string) (SignalSwitch, error) {
	settings, err := store.SignalSettingsTx(ctx, tx, project)
	if err != nil {
		return SignalSwitch{}, err
	}
	sw := SignalSwitch{On: settings.On(), Limits: map[string]float64{}, stored: settings}
	for _, series := range signals.Names() {
		if limit, set := settings.Limit(series); set {
			sw.Limits[series] = limit
		}
	}
	return sw, nil
}

// SeriesReading is one series as the live signals read it at a moment: its value, or why the daemon
// cannot compute it (Absent, with Value unrecorded), its limit (nil for none), whether it holds
// admission (only while admission by signals is on), and the next moment after it at which it
// would cross its limit with no new event, where Due says one is (only for a series with a limit,
// and never for the approvals, which move only at events).
type SeriesReading struct {
	Name   string
	Value  signals.Value
	Absent string
	Limit  *float64
	Holds  bool
	Next   time.Time
	Due    bool
}

// LiveReading is the five series at At, in the order of signals.Names(), and whether admission
// by signals is on.
type LiveReading struct {
	At     time.Time
	On     bool
	Series []SeriesReading
}

// Snapshot is the reading as a pass admits by it: the mode signals.Ceiling while admission by
// signals is on and signals.Off while it is off, never signals.Backoff, and each series' value and
// limit.
func (r LiveReading) Snapshot() signals.Snapshot {
	snapshot := signals.Snapshot{At: r.At, Readings: make(map[string]signals.Reading, len(r.Series))}
	if r.On {
		snapshot.Mode = signals.Ceiling
	}
	for _, series := range r.Series {
		snapshot.Readings[series.Name] = signals.Reading{Value: series.Value, Limit: series.Limit}
	}
	return snapshot
}

// Deadline is the project's deadline at the reading: the earliest next crossing of the series with
// a limit (signals.Earliest), and whether one is due. None is due while admission by signals is
// off, since no crossing then moves a start.
func (r LiveReading) Deadline() (signals.Crossing, bool) {
	if !r.On {
		return signals.Crossing{}, false
	}
	var crossings []signals.Crossing
	for _, series := range r.Series {
		if series.Due {
			crossings = append(crossings, signals.Crossing{Signal: series.Name, At: series.Next})
		}
	}
	return signals.Earliest(crossings)
}

// LiveSignals reads the five series of a project from what the daemon keeps of their inputs, with
// the one definition of each (package signals) that the replay of a recorded window reads its own
// record with: the slot holders and their states (signals.IdleAt), the merge queue's events
// (signals.QueueAt), the provider's minutes of the model requests the hosts report
// (signals.ProviderAt), the kills of the project's issue pods (signals.KillsAt) and the asks that
// wait on the project's default assignee (record.Approvals, by signals.ApprovalState's rule). Each
// read runs in the transaction given, so a pass reads what its own fact kept. The admission that
// reads them builds them (Admission.UseLiveSignals).
type LiveSignals struct {
	admission *Admission
	settings  SignalSettings
	// reporting is the first plugin contract whose host reports its model requests: a turn of a
	// host below it leaves its minutes absent (record.Store.ProviderMinutes).
	reporting int
}

// Read is the reader UseLiveSignals registers as the pass's gate (Admission.UseSignals): the
// snapshot of the five series at at, and whether admission by signals is on. The pass keeps the
// reading it answered (keepPassReading), each series with the reason it cannot be computed,
// which the snapshot does not carry, so the record of changes the pass writes is of its own
// reading.
func (l *LiveSignals) Read(ctx context.Context, tx pgx.Tx, at time.Time) (signals.Snapshot, bool, error) {
	reading, err := l.Reading(ctx, tx, at)
	if err != nil {
		return signals.Snapshot{}, false, err
	}
	keepPassReading(ctx, reading)
	return reading.Snapshot(), reading.On, nil
}

// Reading is each of the five series at at, through tx: its value or why it cannot be computed,
// its limit, whether it holds admission and its next crossing of that limit.
//
// A series that counts over a span is recorded only from the moment the daemon began keeping its
// input (record.Store.SignalInputStatus) plus that span, and the end of that gap is an edge of its
// coverage, which its next crossing names: the kills from an hour after, and the merge queue from 6
// hours after, where no boot's read of GitHub's merge queue failed since. The provider's minutes
// are whole minutes, held only where every request of them was reported, each counted one with
// its token count (record.Store.ProviderMinutes): the headroom reads the minute before at. The
// minute under way at at counts its tokens so far for the headroom's next crossing alone, at the
// boundary where it becomes the minute before, and never as the minute before.
func (l *LiveSignals) Reading(ctx context.Context, tx pgx.Tx, at time.Time) (LiveReading, error) {
	reading, _, _, err := l.read(ctx, tx, at, signals.MinuteBefore(at))
	return reading, err
}

// read is Reading, the provider's minutes from the minute that starts at from to the end of the
// minute under way (from reaching back at least to the minute before at, which the headroom
// reads), and the store's settings its switch and limits were read from (SignalSwitch), which the
// state shows beside them.
func (l *LiveSignals) read(ctx context.Context, tx pgx.Tx, at, from time.Time) (LiveReading, record.ProviderMinutes, store.SignalSettings, error) {
	settings, err := l.signalSwitch(ctx, tx)
	if err != nil {
		return LiveReading{}, record.ProviderMinutes{}, store.SignalSettings{}, err
	}
	reading, minutes, err := l.readUnder(ctx, tx, settings, at, from)
	if err != nil {
		return LiveReading{}, record.ProviderMinutes{}, store.SignalSettings{}, err
	}
	return reading, minutes, settings.stored, nil
}

// signalSwitch is the project's switch and limits of admission by signals, through tx.
func (l *LiveSignals) signalSwitch(ctx context.Context, tx pgx.Tx) (SignalSwitch, error) {
	settings, err := l.settings.SignalSwitch(ctx, tx, l.admission.project)
	if err != nil {
		return SignalSwitch{}, fmt.Errorf("read the settings of admission by signals: %w", err)
	}
	return settings, nil
}

// readUnder is read under settings, the switch and limits already read through tx.
func (l *LiveSignals) readUnder(ctx context.Context, tx pgx.Tx, settings SignalSwitch, at, from time.Time) (LiveReading, record.ProviderMinutes, error) {
	a := l.admission
	var minutes record.ProviderMinutes
	fail := func(err error) (LiveReading, record.ProviderMinutes, error) {
		return LiveReading{}, minutes, err
	}
	reading := LiveReading{At: at, On: settings.On}
	limit := func(name string) *float64 {
		value, set := settings.Limits[name]
		if !set {
			return nil
		}
		return &value
	}
	add := func(series SeriesReading) {
		series.Limit = limit(series.Name)
		series.Holds = settings.On && signals.Reading{Value: series.Value, Limit: series.Limit}.Holds()
		reading.Series = append(reading.Series, series)
	}

	idle, err := l.idle(ctx, tx, at, limit(signals.Idle))
	if err != nil {
		return fail(err)
	}
	add(idle)

	queue, err := l.queue(ctx, tx, at, limit(signals.Queue))
	if err != nil {
		return fail(err)
	}
	add(queue)

	headroom, minutes, err := l.provider(ctx, tx, at, from, limit(signals.Provider))
	if err != nil {
		return fail(err)
	}
	add(headroom)

	kills, err := l.kills(ctx, tx, at, limit(signals.Kills))
	if err != nil {
		return fail(err)
	}
	add(kills)

	approvals, err := a.store.ApprovalsOf(ctx, tx, a.project)
	if err != nil {
		return fail(err)
	}
	add(SeriesReading{Name: signals.Approvals, Value: approvals.Value(), Absent: approvals.Unrecorded})
	return reading, minutes, nil
}

// idle is the idle share of the slots at at (signals.IdleAt), over the holders and their states
// (idleHolders), and its next crossing of limit where it has one (signals.IdleNext). Where the read
// of the holders' claims failed (idleHolders' unread) the idle share is a signal the daemon cannot
// compute, with that failure as its reason and no crossing, so it holds no start.
func (l *LiveSignals) idle(ctx context.Context, tx pgx.Tx, at time.Time, limit *float64) (SeriesReading, error) {
	holders, idleSince, unread, err := l.admission.idleHolders(ctx, tx, at)
	if err != nil {
		return SeriesReading{}, err
	}
	if unread != nil {
		return SeriesReading{Name: signals.Idle, Absent: fmt.Sprintf("the daemon's read of the slot holders' claims failed: %v", unread)}, nil
	}
	idle := SeriesReading{Name: signals.Idle, Value: signals.IdleAt(signals.Coverage{}, holders, idleSince, at, signals.DefaultIdleAfter)}
	if limit != nil {
		idle.Next, idle.Due = signals.IdleNext(signals.Coverage{}, holders, idleSince, at, signals.DefaultIdleAfter, *limit)
	}
	return idle, nil
}

// spanCoverage is the coverage of a series counted over span whose input the daemon began keeping
// at since (kept), and the reason it is not recorded at at, "" where it is: recorded from since
// plus span, which is an edge after at until then.
func spanCoverage(what string, since time.Time, kept bool, span time.Duration, at time.Time) (signals.Coverage, string) {
	if !kept {
		return signals.Coverage{Held: func(time.Time) bool { return false }}, fmt.Sprintf("the daemon has not begun keeping %s", what)
	}
	whole := since.Add(span)
	coverage := signals.Coverage{Held: func(t time.Time) bool { return !t.Before(whole) }}
	if whole.After(at) {
		coverage.Edges = []time.Time{whole}
		return coverage, fmt.Sprintf("the daemon keeps %s from %s, so the span this signal counts is whole from %s",
			what, since.Format(time.RFC3339), whole.Format(time.RFC3339))
	}
	return coverage, ""
}

// queue is the merge queue's wait at at, in hours (signals.QueueAt), over every kept event of each
// pull request that stands in the queue or left it in the 6 hours before at.
func (l *LiveSignals) queue(ctx context.Context, tx pgx.Tx, at time.Time, limit *float64) (SeriesReading, error) {
	a := l.admission
	since, kept, readError, err := a.store.SignalInputStatus(ctx, tx, a.project, signals.Queue)
	if err != nil {
		return SeriesReading{}, err
	}
	coverage, absent := spanCoverage("the merge queue's events", since, kept, signals.QueueExitSpan, at)
	if readError != "" {
		coverage, absent = signals.Coverage{Held: func(time.Time) bool { return false }}, "the boot's read of GitHub's merge queue failed: "+readError
	}
	events, err := a.store.QueueEventsAt(ctx, tx, a.project, at)
	if err != nil {
		return SeriesReading{}, err
	}
	waits := signals.WaitsOf(events)
	series := SeriesReading{Name: signals.Queue, Value: signals.QueueAt(coverage, waits, at)}
	if !series.Value.Recorded {
		series.Absent = absent
	}
	if limit != nil {
		series.Next, series.Due = signals.QueueNext(coverage, waits, at, *limit)
	}
	return series, nil
}

// kills is the kills of the project's issue pods in the hour before at (signals.KillsAt).
func (l *LiveSignals) kills(ctx context.Context, tx pgx.Tx, at time.Time, limit *float64) (SeriesReading, error) {
	a := l.admission
	since, kept, _, err := a.store.SignalInputStatus(ctx, tx, a.project, signals.Kills)
	if err != nil {
		return SeriesReading{}, err
	}
	coverage, absent := spanCoverage("the memory kills of the project's issue pods", since, kept, signals.KillSpan, at)
	kills, err := a.store.MemoryKillsAfter(ctx, tx, a.project, at.Add(-signals.KillSpan))
	if err != nil {
		return SeriesReading{}, err
	}
	series := SeriesReading{Name: signals.Kills, Value: signals.KillsAt(coverage, kills, at)}
	if !series.Value.Recorded {
		series.Absent = absent
	}
	if limit != nil {
		series.Next, series.Due = signals.KillsNext(coverage, kills, at, *limit)
	}
	return series, nil
}

// provider is the provider's headroom at at (signals.ProviderAt), over the project's minutes from
// the minute that starts at from to the end of the minute under way
// (record.Store.ProviderMinutes), as Reading says, and those minutes.
func (l *LiveSignals) provider(ctx context.Context, tx pgx.Tx, at, from time.Time, headroomLimit *float64) (SeriesReading, record.ProviderMinutes, error) {
	a := l.admission
	current := at.Truncate(time.Minute)
	minutes, err := a.store.ProviderMinutes(ctx, tx, a.project, from, current.Add(time.Minute), l.reporting)
	if err != nil {
		return SeriesReading{}, record.ProviderMinutes{}, err
	}
	kept := minutes.Kept()
	// The record as a prediction reads it, the minutes standing as they do at at: the minute under
	// way with its tokens so far, and each minute after it as no request came, held with no token
	// where the minute under way is held.
	under, underHeld := minutes.Read(current)
	predicted := func(start time.Time) (signals.Minute, bool) {
		switch {
		case start.Before(current):
			return minutes.Read(start)
		case start.Equal(current):
			return under, underHeld
		}
		return signals.Minute{Limit: under.Limit}, underHeld
	}

	headroom := SeriesReading{Name: signals.Provider, Value: signals.ProviderAt(minutes.Read, at)}
	if !headroom.Value.Recorded {
		before := signals.MinuteBefore(at)
		minute, held := minutes.Read(before)
		switch {
		case !kept:
			headroom.Absent = "the daemon has not begun keeping the project's model requests"
		case !held:
			headroom.Absent = providerUnheld(minutes, before)
		case minute.Limit <= 0:
			headroom.Absent = "the daemon's configuration gives the project no token limit a minute (signal_token_limit_per_minute)"
		}
	}
	if headroomLimit != nil {
		headroom.Next, headroom.Due = signals.ProviderNext(predicted, at, current.Add(2*time.Minute), *headroomLimit)
	}
	return headroom, minutes, nil
}

// providerUnheld is why the provider's record does not hold the minute that starts at before
// (record.ProviderMinutes.Read): a request of it that was not reported, a counted request of it
// that its host reported with no token count, or both.
func providerUnheld(minutes record.ProviderMinutes, before time.Time) string {
	var why []string
	if !minutes.Reported(before) {
		why = append(why, "a request of the minute before was not reported: a host of the project reports none, or the daemon began keeping them after the minute began")
	}
	switch untold := minutes.Untold(before); untold {
	case 0:
	case 1:
		why = append(why, "a request of the minute before was reported with no token count (uncachedInputTokens), so the minute's tokens are not known")
	default:
		why = append(why, fmt.Sprintf("%d requests of the minute before were reported with no token count (uncachedInputTokens), so the minute's tokens are not known", untold))
	}
	return strings.Join(why, "; ")
}

// idleHolders is how many of the project's issues hold a slot, and the moment each holder whose
// state is idle entered it, the holders' states read as the slots reading reads them
// (blockers.SlotsReading, record.HolderStateOf): one judgement of the line over this
// transaction's reads, and the holders' claims.
//
// The holders' claims are read under a savepoint of tx (tx.Begin), released once they are read,
// as tickRead reads the tick's slots reading. A failed statement aborts the transaction it runs
// in, so where that read fails the savepoint is rolled back, which leaves tx as the pass left it,
// and idleHolders answers no holders and that read's error in unread: the pass that reads the idle
// share then goes on, admitting by the other signals and the cap. A savepoint that does not open,
// roll back or release leaves tx in a state idleHolders cannot tell, so that error is its own and
// the fact rolls back, as tickRead's is.
func (a *Admission) idleHolders(ctx context.Context, tx pgx.Tx, at time.Time) (holders int, idleSince []time.Time, unread, err error) {
	issues, slots, facts, err := a.reread(ctx, tx)
	if err != nil {
		return 0, nil, nil, err
	}
	own := record.OwnSlots(issues, slots)
	rows, facts, line, _, err := blockers.JudgeLine(ctx, tx, a.store, a.project, issues, own, facts, nil, at)
	if err != nil {
		return 0, nil, nil, err
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("open the savepoint the slot holders' claims are read under: %w", err)
	}
	_, held, err := a.slotHolders(ctx, savepoint, blockers.SlotsInputs{Cap: a.cap, Issues: issues, Slots: own, Rows: rows, Facts: facts, Line: line})
	if err != nil {
		if ended := savepoint.Rollback(ctx); ended != nil {
			return 0, nil, nil, errors.Join(err, fmt.Errorf("roll back the savepoint of the slot holders' claims whose read failed: %w", ended))
		}
		return 0, nil, err, nil
	}
	if err := savepoint.Commit(ctx); err != nil {
		return 0, nil, nil, fmt.Errorf("release the savepoint of the slot holders' claims: %w", err)
	}
	for _, holder := range held {
		if holder.State == record.HolderIdle && holder.Since != nil {
			idleSince = append(idleSince, *holder.Since)
		}
	}
	return len(held), idleSince, nil, nil
}
