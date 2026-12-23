package supervise

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/wait"
)

// RereadLine is the line of a claim read again after a refused claim write, at Info
// (settleRefusal, reread): the refused write's own line (RefusedWriteLine) says what was refused,
// and this one what the machine holds now, the state of the row it was built again over, the
// pending delivery that row holds and the end of the window its writes wait out
// (Machine.writesWaitUntil); a read that lands after one that failed adds the events the wait
// dropped (Machine.rereadDropped). It is pinned as a constant for the reason RefusedWriteLine
// is: an operator and a production check read the pair of lines whole. It is exported for the
// reason RefusedWriteLine is: the claim-write-refused notice names both lines whole.
const RereadLine = "supervise: the claim was read again from the store after a refused write"

// AwaitsResultLine is the line of a pending task whose confirmation rests on no result of its
// prompt, at Info: logged at each build of the machine from the store that finds the stored
// delivery confirmed with no successful result recorded (Delivery.Ran), a daemon start's
// (NewMachine) and the read after a refused claim write (reread), at each confirmation the
// question a restart leaves makes on the agent's word alone (confirmByQuestion), and at each turn
// taken for a prompt whose frame was written and never answered (turnByUnansweredPrompt, and an
// unanswered send that keeps the confirmation a turn took while it was out, refused). It names the
// delivery and the event that left the confirmation in doubt (event: "refused claim write",
// "daemon restart", "restart question" or "unanswered prompt"); the claim is the machine logger's
// own attribute. Such a task waits for its own result, and goes out again when none comes within
// the bound (ResentInDoubtLine). It is exported for the reason RereadLine is: a production check
// reads it whole, and counts it to tell a rebuild that found no doubt from a doubt its result
// ended.
const AwaitsResultLine = "supervise: the task's confirmation rests on no result of its prompt; it waits for that result, and the task goes out again if none comes"

// ResentInDoubtLine is the line of the decision to send a task in doubt again (AwaitsResultLine),
// at Info, once for each take-back the bound decides: no result of the task's prompt came within
// the bound after the turn's end, so the task is taken back to go out again rather than retired as
// served. It names the delivery in doubt (delivery), which keeps its id across the take-back, and
// the event that left it in doubt (event); the claim is the machine logger's own attribute. It
// records the decision, not the send: the send that follows keeps its own rules (a pause holds
// it), and a refused write of the take-back builds the machine again with the doubt, so the line
// can come a second time for the same delivery. It is exported for the reason RereadLine is: a
// production check reads it whole.
const ResentInDoubtLine = "supervise: no result came for a task whose confirmation was in doubt; it is taken back and goes out again"

// rereadFailedLine is the line of a read after a refused claim write that failed or answered no
// row, at Warn, at each try (reread): the claim decides nothing until a read lands, and the read
// is tried again at the probe interval.
const rereadFailedLine = "supervise: the claim could not be read again from the store after a refused write"

// claimRefusal is a claim write the rule refused (refusedWrite), as the decision that met it holds
// it until its end (Machine.refusal): the store call, which the lines of the read after it name
// (reread), and the store's error, which every later claim write of the decision answers
// (Machine.write).
type claimRefusal struct {
	store string
	err   error
}

// refused is the claim write the store refused in the decision now running, nil for none: the
// answer of every claim write the decision makes after it, none of which reaches the store
// (Machine.write, and withheld, which every claim write asks).
func (m *Machine) refused() error {
	if m.refusal == nil {
		return nil
	}
	return m.refusal.err
}

// withheld is the answer of a claim write the machine does not send to the store, nil for one it
// sends: the refusal the decision met (refused), and, in the window after a read of the row that
// landed (writesWait), errWritesWait. The policy owes that one (fault.ClaimWrite), so the
// decision goes on over memory as it stands, and the first decision after the window makes the
// write (repair). Every claim write asks it first: the writes through writeClaim and
// writeDelivery, revive's admission and ReleaseNames' release.
//
// The window holds back no claim write of a request a person, the controller or an architect asked
// (askedNow): an end they asked, and a start they asked, with the preparation of an asked retry
// (PrepareAskedRetry). It is the decision, not the request's own write: withheld answers by the
// event the decision runs (Machine.Deciding), or by the locked section of that preparation, and
// handle sets the event before the repair at the decision's head, so the repair of an earlier owed
// write passes the window too. That repair writes what memory already holds, which the window's
// end would write anyway, so such a decision makes at most one write more than the request's own.
// An asked start still starts no process inside the window: its admission and the claim written
// launching are made at once, and its launch at the window's end (revive).
//
// The pacing is there so that a claim whose every write the store refuses tries one write in each
// probe interval and starts no process. A request of a person's, the controller's or an
// architect's makes its few writes and one read of the row, and comes no faster than its asker.
// Holding one back costs what the window was never for: the asker's request is owed in memory
// alone or not made at all, and a daemon that stops inside the window loses it, leaving the row
// the claim as it was — after an end, the session still listed in Dispatch with no process behind
// it (the `stale` run of scripts/e2e/role-holders-real-sessions.sh). A refusal the decision has
// already met still stands above this: it is read first, so an asked request whose own write the
// store has just refused is not sent twice in one decision.
func (m *Machine) withheld() error {
	if err := m.refused(); err != nil {
		return err
	}
	if _, waits := m.writesWait(); waits && !m.askedNow() {
		return errWritesWait
	}
	return nil
}

// askedNow is whether the decision now running handles a request a person, the controller or an
// architect asked (asked), or the locked section now running is an asked retry's preparation
// (PrepareAskedRetry), which only such a request runs. The caller holds mu.
func (m *Machine) askedNow() bool {
	return asked(m.Deciding()) || m.section == prepareAskedRetrySection
}

// asked is whether ev is a request a person, the controller or an architect asked of the claim:
// a stop their route originated (RequestStop.Asked); the operator's close, which only the
// operator's close route sends and so carries no flag; a retry or a fresh session they asked,
// which only their routes send; the operator's spawn and the retry of an architect's review
// assignment, which their routes send as an asked launch (AskedLaunch); and the task the
// operator's spawn carries (RequestDeliver.Asked). Every other event is the daemon's own or the
// agent's, whatever source it names, and is paced by the window as every decision of the daemon's
// own is: a workflow start's row, which the outbox runs again at the window's end, among them.
func asked(ev Event) bool {
	switch r := ev.(type) {
	case RequestStop:
		return r.Asked
	case RequestOperatorClose, RequestAskedRetry, RequestFreshSession:
		return true
	case RequestSpawn:
		return r.From.Origin == launchAsked
	case RequestRetry:
		return r.From.Origin == launchAsked
	case RequestDeliver:
		return r.Asked
	}
	return false
}

// writeClaim is write for a write of the claim's row (Store.PutClaim, PutClaimAndDelivery,
// RetireDelivery). It skips a write that withheld answers, makes every other write as write does,
// and takes into memory the over mark a write that lands answers (Claim.Over): the mark the
// store's trigger left in the write's own statement. A write that fails leaves memory's mark as it
// was.
func (m *Machine) writeClaim(ctx context.Context, call func(context.Context) (bool, error)) error {
	if err := m.withheld(); err != nil {
		return err
	}
	var over bool
	err := m.write(ctx, func(ctx context.Context) (err error) {
		over, err = call(ctx)
		return err
	})
	if err == nil {
		m.claim.Over = over
	}
	return err
}

// writeDelivery is writeClaim for a write of the claim's delivery alone (Store.PutDelivery,
// MarkDeliveryRan), which leaves the claim's row, and its over mark, as they are.
func (m *Machine) writeDelivery(ctx context.Context, call func(context.Context) error) error {
	if err := m.withheld(); err != nil {
		return err
	}
	return m.write(ctx, call)
}

func (m *Machine) writesWait() (time.Time, bool) {
	until := m.writesWaitUntil
	if until.IsZero() {
		return until, false
	}
	if m.deps.Clock.Now().Before(until) {
		return until, true
	}
	m.writesWaitUntil = time.Time{}
	return time.Time{}, false
}

// armWindowEnd arms TimerWindowEnd at the end of the window (Machine.writesWaitUntil) where a
// claim write the window held left a write owed (Machine.owedWrite), so the window's end makes that
// write (repair) whatever else comes. A decision in the window keeps on the owed mark what it does
// outside the machine once its record is written, and the durable report it owes (recorded,
// oweDurableState), and only a write that makes the owed write acts on them. A decision that let
// the claim's process go is followed by no observation of that process, so without this timer
// those acts and that report would wait for an event that may never come.
//
// unlock calls it after settleRefusal, once the decision's rows have run, so the decision's own
// let-go (letGo, whose disarmAll disarms every timer) cannot take it off again. A timer already
// armed is the one for this window, since a refusal's rebuild disarms every timer and builds none
// of this kind (giveBackHeld, build). Once the window has ended, or with nothing owed, it arms
// nothing.
func (m *Machine) armWindowEnd() {
	if m.owedWrite == nil {
		return
	}
	until, waits := m.writesWait()
	if !waits {
		return
	}
	if _, armed := m.timers[TimerWindowEnd]; armed {
		return
	}
	m.armAt(TimerWindowEnd, until, "")
}

func (m *Machine) windowEnded(timer Timer) {
	if a, armed := m.timers[TimerWindowEnd]; armed && a.seq == timer.Seq {
		delete(m.timers, TimerWindowEnd)
	}
}

// settleRefusal ends a decision in which the store refused a claim write (Machine.refusal), and
// returns at once in one that met none: it clears the refusal, so it runs once whichever of its two
// callers comes first — handle's own defer, which runs before every other end of a decision of an
// event, and unlock, the end of every other locked section.
//
// It gives back first what the refused decision held (giveBackHeld), then reads the claim and its
// pending delivery from the store and builds the machine again over the row it read (reread).
func (m *Machine) settleRefusal(ctx context.Context) {
	refusal := m.refusal
	if refusal == nil {
		return
	}
	m.refusal = nil
	m.giveBackHeld()
	m.reread(ctx, refusal.store)
}

// reread reads the claim and its pending delivery from the store (Store.ReadClaim), once, under
// the claim-write bound (bounded), after a refused write, and at each retry while the read is owed
// (awaitRead). store identifies the read in the log.
//
// A read that lands builds the machine again over the row it read (rebuild). After a refused
// write it also opens a window: until a probe interval from now no claim write reaches the store
// (Machine.writesWaitUntil, withheld). A claim whose every write is refused thus tries one write
// in each probe interval, and a
// launch in the window starts no process, since a launch's first step is its launching write and
// the launch ends where that write fails (writeTry). No launch is dropped for it: one whose
// launching write the window held is tried again at the probe interval, the revive of a start the
// daemon raised answers the window's wait, and whoever raised it makes it again at the window's
// end, a start a person, the controller or an architect asked is admitted at once and launched at
// the window's end (revive), and a release of an unfinished launch waits for that end
// (ReleaseUnfinishedLaunch), which the boot's sweep tries again. No act of
// a decision is dropped either: one whose write the window held and left owed keeps its acts and
// its report on the owed mark, and the window's end makes that write (TimerWindowEnd,
// armWindowEnd).
//
// A read that fails, or that finds no row, builds nothing: the read is owed (Machine.rereadOwed)
// and tried again at the probe interval (TimerReread), and the claim decides nothing until one
// lands (awaitRead). What the refused decision held is given back all the same, and that
// decision's end gives back the rest (unlock's endPodPark and endRefreshLane); it
// publishes nothing, so every reader reads the claim as it was published before that decision.
func (m *Machine) reread(ctx context.Context, store string) {
	reading, cancel := m.bounded(ctx)
	row, found, err := m.deps.Store.ReadClaim(reading, m.claim.Token)
	cancel()
	probe := m.deps.Timeouts.Probe
	if err != nil || !found {
		m.rereadOwed = store
		m.arm(TimerReread, probe, "")
		m.log.Warn(rereadFailedLine, "store", store, "found", found, "error", err, "retry", probe)
		return
	}
	owed, dropped := m.rereadOwed != "", m.rereadDropped
	m.rereadOwed, m.rereadDropped = "", nil
	advance := m.rereadWork(&row)
	m.rebuild(ctx, row)
	m.writesWaitUntil = m.deps.Clock.Now().Add(probe)
	m.workAdvance = advance
	if len(advance.IDs) > 0 {
		// The refused write's window applies to the retained loss too. Its end makes the
		// pending invalidation, rather than trying a second write during this rebuild.
		m.oweWrite("WorkRevision", errWorkRevisionPending)
	}
	attrs := []any{"store", store, "state", row.State, "generation", row.Generation, "delivery", pendingID(row.Pending),
		"writesWaitUntil", m.writesWaitUntil}
	if owed {
		total := 0
		for _, n := range dropped {
			total += n
		}
		attrs = append(attrs, "dropped", total, "droppedEvents", dropped)
	}
	m.log.Info(RereadLine, attrs...)
}

// awaitRead is handle while a read of the claim's row is owed after a refused claim write
// (Machine.rereadOwed): it decides nothing over the memory that decision left. The read's own timer
// tries the read (reread). A request is answered a wait until that timer's next try (rereadWait),
// and so is the end of a compaction, whose answer is what Machine.Compact reads of it; the caller
// asks again then. Every other event is dropped, counted by its kind (Machine.rereadDropped), and
// named in the line of the read that lands.
func (m *Machine) awaitRead(ctx context.Context, ev Event) error {
	if timer, ok := ev.(Timer); ok && timer.Kind == TimerReread {
		if pass, err := m.fence(ctx, ev); !pass {
			return err
		}
		m.reread(ctx, m.rereadOwed)
		return nil
	}
	_, request := requestName(ev)
	if _, ending := ev.(CompactEnded); request || ending {
		return m.rereadWait()
	}
	if m.rereadDropped == nil {
		m.rereadDropped = map[eventKind]int{}
	}
	m.rereadDropped[kindOf(ev)]++
	return nil
}

func (m *Machine) rereadWait() error {
	if m.evicted.Load() {
		return ErrEvicted
	}
	if m.rereadOwed == "" {
		return nil
	}
	next := m.timers[TimerReread].due
	return wait.Until(next, fmt.Sprintf("claim %s decides nothing until its row is read again after a refused claim write; the read is tried again at %s",
		m.claim.Token, next.UTC().Format(time.RFC3339)))
}

// giveBackHeld is the first half of the rebuild, run before the read so that a read that fails
// leaves nothing held either: what the refused decision held, given back through each one's own
// owner. That is every timer (disarmAll, which gives up a paced wake's place through the wake's
// placeTimer), the wake, a relaunch left waiting, a stale-plugin relaunch's
// mark and the plugin intent, the send in flight and the prompts outstanding (forgetSend,
// forgetOutstanding), and what the refused decision was to do outside the machine once its record
// was written (Machine.awaitingRecord): the refused write acts on nothing. The outcomes of that
// send and of those prompts are then fenced as a daemon start fences them (fenceOutcome): an
// outcome of another generation or of another delivery than the rebuilt claim's pending one is
// stale, as are one of that delivery after its result was recorded (Delivery.Ran) and a refusal
// of a send that wrote no prompt because an answer reached it first (errSendAnswered). An outcome
// whose send pointer differs from the machine's latest send is stale too (fence=send), even after
// that send's outcome. Any other outcome of that delivery at its generation with no result
// recorded is taken and settles the confirmation the rebuild leaves in doubt (restoredDoubt):
// an acknowledgement adds a prompt whose result is awaited, and a refusal takes it back.
//
// The start parked at the issue pod's gate, the refresh credit and the record of a logged join
// stay in their fields: unlock gives them back against the claim the decision leaves, as it does
// at the end of every decision (endPodPark, endRefreshLane, endLoggedWake).
func (m *Machine) giveBackHeld() {
	m.disarmAll()
	m.wake, m.relaunch = nil, nil
	m.staleRelaunch, m.turnRepoint, m.pluginRelaunch = nil, nil, nil
	m.forgetSend()
	m.forgetOutstanding()
	m.awaitingRecord = afterRecord{}
}

// rebuild is the second half of the rebuild: the machine built again over row, the claim and its
// pending delivery as the store holds them, through the build NewMachine builds every machine
// through (build), so it holds what a daemon start builds over that row but for what it keeps of
// memory and the event a confirmation it finds in doubt is named by ("refused claim write", where a
// daemon start names "daemon restart": Machine.restoredDoubt, AwaitsResultLine). Every field of
// Machine is built or kept, and
// TestARefusedWriteLeavesTheMachineAsADaemonStartBuildsIt holds the kept list beside this one.
//
// Kept as they are, each for its reason:
//
//   - mu, idle, decidingMu, deciding: the lock the decision holds, and its waiters.
//   - ctx, deps, log: the values NewMachine was given.
//   - onDurableState: the daemon installs it after NewMachine (internal/daemon's supervisor.add).
//   - keptPlace: the position a stop kept for the claim's next launch (keepWakePlace), still held
//     in memory across a refused write; a spent one reads as none (IsZero).
//   - view: readers hold the pointer, and build publishes the rebuilt claim into it.
//   - stopping: true only inside a runtime call of this decision.
//   - seq: a timer armed before the rebuild must stay fenced out by its sequence.
//   - lastSend: a later send still fences an older attempt after its own acknowledgement.
//   - goroutines: sends and revocations still running report to it, and Wait waits on it.
//   - startMu, cancelStart, startStopped: a start's cancel belongs to the decision that holds mu.
//   - turnOutcomeDecided: a test's hook.
//   - launchWritten: the channel of the decision HandleStart runs, set and cleared by that
//     decision's handle, so it belongs to the decision and not to the claim.
//   - answering: the early answer of the decision HandleAnswering runs, set and cleared by that
//     decision's handle, as launchWritten is.
//   - turnOutcomeFailed: HandleTurnOutcome reads it, and clears it, after the rebuild.
//   - storeFaultTold: the hour bound of a session store's notice, which a rebuild must not tell
//     again.
//   - sentThrough: the stream's registration sequence goes on rising in this daemon's run.
//   - answer, steppedAt, openCalls: what this daemon observed of the agent; the stall backstop's
//     fence reads steppedAt.
//   - podPark, refreshCredit, parkedWake: kept to the end of the decision, and settled there by
//     unlock against the rebuilt claim (giveBackHeld, endLoggedWake).
//   - askDelivered: a publish of an update round's ask that happened and whose mark the store
//     refused (PublishUpdateAsk), which the row read again does not hold.
//   - bootRelaunching: whether the decision in flight is one of the boot's relaunch, set and
//     cleared by that decision's handle (endBootRelaunch), as launchWritten is.
//   - committing: the answer of the launch of the generation it names and the phase entry of the
//     task it was read for (roleCommits), which the launch's spec gave or a read of it made. The
//     row records that launch's process where it names that generation, and that process's task of
//     that entry is judged by the definition in force at the entry; a row of another generation, or
//     a task of another entry, is fenced off, and the next decision that asks reads again.
//
// Set by the rebuild, the state of the rule itself: refusal, cleared as the rebuild begins
// (settleRefusal); rereadOwed and rereadDropped, set while no read of the row has landed and
// cleared by the read that lands; writesWaitUntil, the end of the window that read opens (reread).
// The timer of the window's end (TimerWindowEnd) is no part of a rebuilt machine: the rebuild
// disarms every timer, and only a decision in the window that leaves a write owed arms it
// (armWindowEnd).
//
// Built, among the rest, is the doubt of a confirmation the row holds with no result of its
// prompt recorded (Machine.restoredDoubt): the send and the prompts outstanding that a refused
// decision held go (giveBackHeld), and so does what memory knew of a result taken (ranTask), so the
// rebuilt machine reads the row as a daemon start does. Its bound is no part of a rebuilt machine
// either: the end of the rebuilding decision arms it, with the window's end its earliest due, and
// the rebuild's connection standing (armRestoredResult).
//
// Kept in part:
//
//   - registeredPods: the row's joined with memory's, since the pods an agent registered in are
//     none of the row's (build).
//   - previous, stopUnconfirmed: a process this daemon let go still runs in this runtime, which a
//     restart has none of; but a previous the row records is the claim's process again, and is
//     cleared with the mark of its stop. That is the process an end of a live process or a
//     stop or a close stopped or released before its record, where the store then refused that
//     record (endNow, end): the rebuilt claim records it as the row does, and the next
//     observation finds it gone and recovers it as a daemon start over the same row would.
//   - registration, registrationRefused, identity, enrollmentSent, helloKey: kept where the row
//     records the process each is for, since that process's shim sends this daemon no second
//     hello; otherwise the registration is stopped and each is zeroed (keepRowsProcess).
//   - podLoad: kept where the row records the process whose load it holds, since a load has a
//     bound once started; otherwise ended (keepRowsProcess).
//
// The claim's enrollment is the row's: one memory holds and the row does not is revoked at the
// broker, as the boot revokes one its repair detaches (internal/daemon's supervisor.restore). What
// the refused decision was to do outside the machine is dropped (giveBackHeld), and so is what the
// owed mark held for its write (owedClaimWrite.after): the row records the process, the
// enrollment and the registration those acts would have ended.
//
// Two things differ from a daemon start's machine on purpose. A process memory records and the row
// does not — a start whose locator write was refused — is stopped, and it becomes the process the
// claim last ran (previous): no row names it, and in this daemon's run no orphan sweep stops it. A
// stop the runtime refuses is logged at Error and leaves stopUnconfirmed set. A process a refused
// decision let go after the runtime stopped it, which the row still records (endNow, end), is
// no such process: memory's claim records none any more, so it is not stopped again. And a row that
// names a launch no process carries (Claim.UnfinishedLaunch) — a live state with no process, the
// shape a daemon start repairs as unfinished — is left to be launched
// again at the probe interval (relaunchLater), uncharged and paced, since nothing else would
// relaunch it; the launch's first step is its own claim write (writeTry), so a store that refuses
// every write starts no process. That relaunch waits for the boot's proof that no process of a
// launch the previous daemon left unfinished still runs (Deps.BootReconciled): before it, the row
// may be such a launch, which the boot alone releases and launches once its orphan
// reconciliation succeeds. The proof is the daemon's, set once and never cleared, so no row the
// rebuild reads can contradict it, and a boot release the store refused leaves the claim's
// relaunch to the machine, which the boot's next sweep finds waiting (ReleaseUnfinishedLaunch). A
// row queued with the boot's relaunch owed (Claim.OwedBootRelaunch) has its retry armed the same
// way (armBootRelaunch): no process carries it either, and the mark is the row's, so the rebuild
// reads who owes the launch from the store, not from what the refused decision held.
func (m *Machine) rebuild(ctx context.Context, row Claim) {
	process, enrollment := m.claim.Locator, m.claim.Enrollment
	m.keepRowsProcess(row)
	if enrollment != nil && (row.Enrollment == nil || *row.Enrollment != *enrollment) {
		m.revoke(*enrollment)
	}
	if p := m.previous; p != nil && row.Locator != nil && p.Incarnation == row.Locator.Incarnation {
		m.previous, m.stopUnconfirmed = nil, false
	}
	m.build(row, doubtEventRefusedWrite)
	if process != nil && (row.Locator == nil || row.Locator.Incarnation != process.Incarnation) {
		m.previous = process
		if err := m.stopPrevious(ctx); err != nil {
			m.log.Error("supervise: after a refused claim write, the runtime did not stop the process the claim's row does not record",
				"incarnation", process.Incarnation, "error", err)
		}
	}
	switch {
	case !m.bootReconciled():
	case row.UnfinishedLaunch():
		m.relaunchAtProbe(launchTry{from: row.LaunchFrom})
		m.publish()
	case row.OwedBootRelaunch():
		m.armBootRelaunch(nil)
		m.publish()
	}
}

// keepRowsProcess keeps, of what memory holds about the claim's process, what is about the process
// row records, and lets the rest go through its own owner: the load of the issue pod's start
// (endLoad), the pod-session registration (stopRegistration), and the marks of that registration
// and of the hello, the identity and its enrollment's send, each bound to its incarnation. The
// process memory last recorded is the one the claim records, or the one a let-go the store refused
// moved into previous (letGo), whose marks that let-go left standing for its record.
func (m *Machine) keepRowsProcess(row Claim) {
	records := func(incarnation string) bool {
		return incarnation != "" && row.Locator != nil && row.Locator.Incarnation == incarnation
	}
	if hold := m.podLoad; hold != nil && (row.Locator == nil || row.Generation != hold.line.generation) {
		m.endLoad(podEndFor(row.State, podProcessEnded))
	}
	if r := m.registration; r != nil && !records(r.incarnation) {
		m.stopRegistration()
	}
	if !records(m.registrationRefused.incarnation) {
		m.registrationRefused = registrationKey{}
	}
	if m.identity != nil && !records(m.identity.incarnation) {
		m.identity = nil
	}
	if !records(m.helloKey.incarnation) {
		m.helloKey = helloKey{}
	}
	last := m.claim.Locator
	if last == nil {
		last = m.previous
	}
	if last == nil || !records(last.Incarnation) {
		m.enrollmentSent = false
	}
}
