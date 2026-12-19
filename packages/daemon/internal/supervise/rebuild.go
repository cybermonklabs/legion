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
// (NewMachine) and the read after a refused claim write (reread), and at each confirmation the
// question a restart leaves makes on the agent's word alone (confirmByQuestion). It names the
// delivery and the event that left the confirmation in doubt (event: "refused claim write",
// "daemon restart" or "restart question"); the claim is the machine logger's own attribute. Such a
// task waits for its own result, and goes out again when none comes within the bound
// (ResentInDoubtLine). It is exported for the reason RereadLine is: a production check reads it
// whole, and counts it to tell a rebuild that found no doubt from a doubt its result ended.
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

// refusedEditsLine is the line, at Error, of a refused claim write while the machine carries
// stale-adoption commits that no claim write holding them has landed for (Machine.carriedEdits),
// written once per refusal (settleRefusal): the rebuild builds memory's claim again over a row
// that does not hold them, so only the carry, which is memory alone, still holds them. It names
// the commits (editsCommits), the delivery the adoption that named them was made for, the refused
// store call and its error, and, where the refusal ended the send of an adoption that failed
// after naming them, that adoption's error (adoptionError), which no task counts then.
const refusedEditsLine = "supervise: the store refused a claim write before the claim's row held the commits the adoption left the edits in; the claim carries them and writes them again once its row is read, and a daemon restart before that loses them"

// claimRefusal is a claim write the rule refused (refusedWrite), as the decision that met it holds
// it until its end (Machine.refusal): the store call, which the lines of the read after it name
// (reread), and the store's error, which every later claim write of the decision answers
// (Machine.write). adoptionErr is the error of an adoption that failed after naming the commits
// whose write the refusal met, set where that write was leftEdits' and the refusal ended its send,
// so no outcome counts it: the line of the commits the refusal drops names it (refusedEditsLine).
type claimRefusal struct {
	store       string
	err         error
	adoptionErr error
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
// write (repair). Every claim write asks it first: the writes through writeClaim, revive's
// admission and ReleaseNames' release.
//
// The window holds back no claim write of a decision a person or the controller asked an end in
// (asksAnEnd). It is the decision, not the end's own write: withheld answers by the event the
// decision runs (Machine.Deciding), and handle sets that before the repair at the decision's
// head, so the repair of an earlier owed write passes the window too. That repair writes what
// memory already holds, which the window's end would write anyway, so such a decision makes at
// most one write more than the request's own.
//
// The pacing is there so that a claim whose every write the store refuses tries one write in each
// probe interval and starts no process. A request of a person's or the controller's makes one
// write and one read of the row, and comes no faster than its asker. Holding one back costs what
// the window was never for: the asker is answered that the claim's writes wait, the end is owed
// in memory alone, and a daemon that stops inside the window loses it, leaving the row the claim
// as it was — the session still listed in Dispatch, with no process behind it (the `stale` run of
// scripts/e2e/role-holders-real-sessions.sh). A refusal the decision has already met still stands
// above this: it is read first, so an asked end whose own write the store has just refused is not
// sent twice in one decision.
func (m *Machine) withheld() error {
	if err := m.refused(); err != nil {
		return err
	}
	if _, waits := m.writesWait(); waits && !asksAnEnd(m.Deciding()) {
		return errWritesWait
	}
	return nil
}

// asksAnEnd is whether ev is an end a person or the controller asked of the claim: a stop or a
// suspension their route originated (RequestStop.Asked, RequestSuspend.Asked), or the operator's
// close, which only the operator's close route sends and so carries no flag. Every other event
// is the daemon's own or the agent's, whatever source it names, and is paced by the window as
// every decision of the daemon's own is.
func asksAnEnd(ev Event) bool {
	switch r := ev.(type) {
	case RequestStop:
		return r.Asked
	case RequestSuspend:
		return r.Asked
	case RequestOperatorClose:
		return true
	}
	return false
}

// writeClaim is write for a claim write. It skips a write that withheld answers and makes every
// other write as write does.
func (m *Machine) writeClaim(ctx context.Context, call func(context.Context) error) error {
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
// Where the machine still carries stale-adoption commits after that read (Machine.carriedEdits) —
// the read failed, or the row it read does not hold them and reread recorded them again — the
// refusal dropped them from memory's claim, and one Error line names them (refusedEditsLine). It
// is written here, and not where the refused write was asked for, so that every refusal of every
// decision writes it, a refusal whose read fails included, and writes it once: the refusal is
// settled once, and the tries of a read owed after it (awaitRead) go through reread alone.
func (m *Machine) settleRefusal(ctx context.Context) {
	refusal := m.refusal
	if refusal == nil {
		return
	}
	m.refusal = nil
	m.giveBackHeld()
	m.reread(ctx, refusal.store)
	if carry := m.carriedEdits; len(carry.commits) > 0 {
		attrs := []any{"delivery", carry.delivery, "editsCommits", carry.commits, "store", refusal.store, "error", refusal.err}
		if refusal.adoptionErr != nil {
			attrs = append(attrs, "adoptionError", refusal.adoptionErr)
		}
		m.log.Error(refusedEditsLine, attrs...)
	}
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
// launching write the window held is tried again at the probe interval, a request's whose admission
// it would hold is made at the window's end (reviveAfterWindow), and a release of an uncertain
// launch waits for that end (ReleaseUncertainLaunch), which the boot's sweep tries again. No act of
// a decision is dropped either: one whose write the window held and left owed keeps its acts and
// its report on the owed mark, and the window's end makes that write (TimerWindowEnd,
// armWindowEnd).
//
// A read that lands also settles the stale-adoption commits the machine carries
// (Machine.carriedEdits), which leftEdits set when memory took them and the rebuild kept: where
// the row holds them all the carry ends, and otherwise they are recorded again on the rebuilt
// claim and the claim is written through the rule (persist), which the window owes and makes at
// its end. The carry stays until a claim write holding them lands (settleOwedWrite). It settles
// the answer of a start of the working copy at the issue's branch the machine carries
// (Machine.carriedStart) the same way: where the rebuilt claim's task is the task the start was
// made for and still owes its start, the task keeps the answer again (keepCarriedStart), and the
// claim and the task are written together through the rule (putClaimAndPending), a write that
// carries the commits too; where the row's task holds the answer already, or is another task or
// none, that carry ends. It stays until a write of the claim and the task holding the answer lands
// (startWritten).
//
// A read that fails, or that finds no row, builds nothing: the read is owed (Machine.rereadOwed)
// and tried again at the probe interval (TimerReread), and the claim decides nothing until one
// lands (awaitRead). What the refused decision held is given back all the same, and that
// decision's end gives back the rest (unlock's endPodPark, endRefreshLane and tellWakeQueue); it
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
	edits := false
	if len(m.carriedEdits.commits) > 0 {
		if m.carriedEdits.heldBy(m.claim.LeftEdits) {
			m.carriedEdits = carriedEdits{}
		} else {
			m.claim.LeftEdits = m.claim.LeftEdits.with(m.carriedEdits.commits, m.carriedEdits.delivery, m.carriedEdits.at)
			m.unmarkCarried(sentences{leftEdits: true})
			edits = true
		}
	}
	switch {
	case m.keepCarriedStart():
		_ = m.writeClaimAndPending(ctx)
	case edits:
		_ = m.persist(ctx)
	}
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
// placeTimer), the wake, a relaunch left waiting, the held suspension, a stale-plugin relaunch's
// mark and the plugin intent, the send in flight and the prompts outstanding (forgetSend,
// forgetOutstanding), and what the refused decision was to do outside the machine once its record
// was written (Machine.awaitingRecord): the refused write acts on nothing. The outcomes of that
// send and of those prompts are then fenced as a daemon start fences them (fenceOutcome): an
// outcome of another generation or of another delivery than the rebuilt claim's pending one is
// stale, as are one of that delivery after its result was recorded (Delivery.Ran) and a refusal
// of a send that wrote no prompt because an answer reached it first (errSendAnswered). An outcome
// whose send pointer differs from the machine's latest send is stale too (fence=send), even after
// that send's outcome, as is one its prompt's result already answered (sending.resulted). Any
// other outcome of that delivery at its generation with no result recorded is taken and settles
// the confirmation the rebuild leaves in doubt (restoredDoubt): an acknowledgement adds a prompt
// whose result is awaited, and a refusal takes it back.
//
// The start parked at the issue pod's gate, the refresh credit, the wake wait the daemon was told
// of and the record of a logged join stay in their fields: unlock gives them back against the claim
// the decision leaves, as it does at the end of every decision (endPodPark, endRefreshLane,
// endLoggedWake, tellWakeQueue).
func (m *Machine) giveBackHeld() {
	m.disarmAll()
	m.wake, m.relaunch = nil, nil
	m.held, m.heldLaunch = nil, false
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
//   - keptPlace: the position a suspension or stop kept for the claim's next launch
//     (keepWakePlace), still held in memory across a refused write; a spent one reads as none (IsZero).
//   - view: readers hold the pointer, and build publishes the rebuilt claim into it.
//   - stopping: true only inside a runtime call of this decision.
//   - turnsEnded: a count the daemon reads across decisions (internal/daemon's supervisor.add).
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
//   - adoptionBackgroundHold: a daemon start begins with no adoption notice cached. Rebuild
//     keeps the cache so a refused claim write does not repeat a log or notice already sent.
//   - adoptionTurnHold: keeps the delivery's first turn-hold time and its notice decision. A
//     refused claim write must neither restart the wait nor repeat a notice.
//   - sentThrough: the stream's registration sequence goes on rising in this daemon's run.
//   - answer, steppedAt, openCalls: what this daemon observed of the agent; the stall backstop's
//     fence reads steppedAt.
//   - podPark, refreshCredit, queueTold, parkedWake: kept to the end of the decision, and settled
//     there by unlock against the rebuilt claim (giveBackHeld, endLoggedWake).
//   - askDelivered: a publish of an update round's ask that happened and whose mark the store
//     refused (PublishUpdateAsk), which the row read again does not hold.
//   - carriedEdits: the stale-adoption commits memory took (leftEdits), carried from that moment,
//     before any write, until a claim write holding them lands (settleOwedWrite), which the row
//     read again does not hold yet: recorded again on the rebuilt claim once a read lands (reread).
//   - carriedStart: the answer of a start at the branch, carried with each keep of it (keepStarted),
//     the first as soon as the start runs (startRan), before the mark and the adoption, until a
//     write of the claim and its task holding it lands (startWritten): kept again on the rebuilt
//     claim's task once a read lands (reread, keepCarriedStart).
//   - bootRelaunchOwed: whether the boot's relaunch of a launch it released is still to be
//     decided, which the row read again does not hold; that relaunch's decision clears it.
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
//   - restoredDoubt.invalidatedAt: the confirmation that stood when leftEdits recorded a stale
//     adoption's commits, where the store refused that decision's write. build keeps it only while
//     the row still holds that confirmation under the same id, since no row records it and a daemon
//     start has none; the turn's end takes that confirmation back (settle).
//   - registeredPods: the row's joined with memory's, since the pods an agent registered in are
//     none of the row's (build).
//   - previous, stopUnconfirmed: a process this daemon let go still runs in this runtime, which a
//     restart has none of; but a previous the row records is the claim's process again, and is
//     cleared with the mark of its stop. That is the process a suspension of a live process or a
//     stop or a close stopped or released before its record, where the store then refused that
//     record (suspendNow, end): the rebuilt claim records it as the row does, and the next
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
// decision let go after the runtime stopped it, which the row still records (suspendNow, end), is
// no such process: memory's claim records none any more, so it is not stopped again. And a row that
// names a launch no process carries (Claim.UnfinishedLaunch) — a live state with no process, or a
// released launch, the two shapes a daemon start repairs as unfinished — is left to be launched
// again at the probe interval (relaunchLater), uncharged and paced, since nothing else would
// relaunch it; the launch's first step is its own claim write (writeTry), so a store that refuses
// every write starts no process.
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
	if row.UnfinishedLaunch() {
		m.relaunchLater(m.deps.Timeouts.Probe, WakeLaunch, m.launchFromTop(launchTry{}))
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
