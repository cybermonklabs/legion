package admit

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// State reads all three architect stalls. Admission only sends the overdue design report
// reminder, to the root's own architect.

// architectStall is a root's stall arm and its reading time. Only the overdue design
// report carries a reason, because it is the only arm sent as a notice.
type architectStall struct {
	root record.Issue
	arm  record.ArchitectStallArm
	why  string
	at   time.Time
}

// mark is the stall as the mark that keeps its arm to one wake keys it (record.ArchitectStall).
func (s architectStall) mark() record.ArchitectStall {
	return record.ArchitectStall{Issue: s.root.Key, Tree: s.root.Tree, Generation: s.root.TreeRun(), Arm: s.arm, At: s.at}
}

// stallMarks is the mark of each of stalls, in their order.
func stallMarks(stalls []architectStall) []record.ArchitectStall {
	marks := make([]record.ArchitectStall, len(stalls))
	for i, stall := range stalls {
		marks[i] = stall.mark()
	}
	return marks
}

// architectStalls reads each root's stalls in state order. The sweep and admission pass ask
// only for overdue design reports; state also reads the two handshake stalls. These two arms
// can hold for roots without slots. The design report arm reads an admitted root without a
// registered design-gate step, and uses its slot's admission time.
//
// The caller does not read stalls while the project is paused and passes the last pause's end
// as floor. The design report arm also reads the pause's architect let-outs and the first
// confirmation of the current entry, where present.
func (a *Admission) architectStalls(ctx context.Context, tx pgx.Tx, read slotReading, facts record.LineFacts,
	floor stallFloor, includeHandshake bool,
) ([]architectStall, error) {
	letOuts, err := a.readPauseLetOuts(ctx, tx, floor, a.now())
	if err != nil {
		return nil, err
	}
	var stalls []architectStall
	for _, held := range read.holders {
		if held.role != claim.RoleArchitect {
			continue
		}
		root, run := held.issue, read.runs[held.token]
		row := read.architects[root.Key]
		now := a.now()
		if includeHandshake {
			tookNothing, err := a.architectTookNothing(ctx, tx, root, row, run, floor, now)
			if err != nil {
				return nil, err
			}
			if tookNothing {
				stalls = append(stalls, architectStall{root: root, arm: record.ArchitectTookNothing, at: now})
			}
			if architectClaimUnreachable(root, row, run, floor, now) {
				stalls = append(stalls, architectStall{root: root, arm: record.ArchitectClaimUnreachable, at: now})
			}
		}
		if why := architectSlowBeforeGate(root, facts.Gates[root.Tree], held.admittedAt, row, run, floor, letOuts[root.Key], now); why != "" {
			stalls = append(stalls, architectStall{root: root, arm: record.ArchitectSlowBeforeGate, why: why, at: now})
		}
	}
	return stalls, nil
}

// stallFloor is the moment no arm of the stall reading counts time from before: the end of the
// project's latest pause, and the zero value for a project no pause has ended. A pause stops the
// project's architects and holds every start and every task the daemon would send them (record's
// pauseHolds, supervise's sendPending), so while it stood an architect could register no step of
// its gate, take no task and be relaunched by no start. That time is no time the architect failed
// to use. So each arm whose bound is a stretch of time counts it from the later of the moment it
// names and this one, as no stuck clock starts before the resume either (decision 14 and
// departure 2 of dispatch://INFRA-3759, store.SetProjectResumeClocksTx). Without it, the resume's
// own pass would queue notices for stalls the pause caused and spend their marks for the run.
//
// The floor alone leaves the resume's wave of launches counted: the stuck clocks start at the
// let-out of each launch the wake pacing lets out (store.Store.SetResumeClock), and an architect
// far back in the wave waits longer than the first arm's bound before its own launch. So the first
// arm counts nothing while the architect's agent is not up (tookNothingSince), and the third
// counts from no earlier than the let-out of the launch the pause owed the architect and, once
// the architect has confirmed its entry's task, than that first confirmation
// (architectSlowBeforeGate, readPauseLetOuts).
type stallFloor struct {
	pause int64
	at    time.Time
}

// readStallFloor is whether the project stands paused and, where it does not, the floor of its
// stall reading, in one read through tx (store.OpenOrLastPauseTx, the project's open pause or
// else its newest ended one); a paused project has no floor. Each of its readers reads it once,
// before anything else, and hands the floor to what counts from it (tellStalledTrees,
// architectStalls): the admission pass (promoteHolds), the entry sweep's pass (convergeEntries),
// the sweep's gate (OwesEntryWork) and the state's reading of the arms (ArchitectStallArms).
//
// The pause is read on the reader's own transaction rather than from the daemon's flag
// (internal/pause's Service.Paused): the reader then judges the pause in the snapshot it judges
// everything else in, a pause a daemon of an earlier release made during an upgrade (it takes no
// project hold) counts before this daemon's next sweep reads it, and the read is of the table and
// the key the outbox's claim reads (record's outboxPauseFree).
func (a *Admission) readStallFloor(ctx context.Context, tx pgx.Tx) (stallFloor, bool, error) {
	p, found, err := store.OpenOrLastPauseTx(ctx, tx, a.project)
	if err != nil {
		return stallFloor{}, false, fmt.Errorf("read whether %s is paused and when its last pause ended: %w", a.project, err)
	}
	if !found {
		return stallFloor{}, false, nil
	}
	if !p.Ended() {
		return stallFloor{}, true, nil
	}
	return stallFloor{pause: p.ID, at: p.EndedAt}, false, nil
}

// readPauseLetOuts is, by root key, when the wake pacing let out the launch of the root's
// architect that the floor's pause held (store.PauseLetOutsTx, the stuck clock of the architect's
// resume of that pause), read once per reading through tx, and nothing for a project no pause has
// ended. A root whose architect the pause held no launch of is absent. The pause owes an
// architect it stops a launch where the architect holds a task it did not finish or a launch the
// pacing had parked, and it holds each wake of an architect that arrives while it stands; the
// resume lets each such launch out through the pacing, so the architect could take no turn
// before that let-out. A launch that still waits in the pacing's queue has no let-out yet, and
// reads as let out at now, the reading's own moment, so no time counts while it waits.
func (a *Admission) readPauseLetOuts(ctx context.Context, tx pgx.Tx, floor stallFloor, now time.Time) (map[string]time.Time, error) {
	if floor.pause == 0 {
		return nil, nil
	}
	project, err := claim.ProjectToken(a.project)
	if err != nil {
		return nil, err
	}
	letOuts, err := store.PauseLetOutsTx(ctx, tx, project, floor.pause, claim.RoleArchitect, now)
	if err != nil {
		return nil, fmt.Errorf("read the architect let-outs of %s for the architect-stalled arms: %w", a.project, err)
	}
	return letOuts, nil
}

// count is the moment a wait of the project counts its bound from, given the moment the wait
// names (since): since, or the floor where the floor is later. Each arm counts its bound so, and
// the stalled-tree notice a tree's quiet time (tellStalledTrees); the second arm hands the
// floor's moment to workflow.ArchitectRelaunchOf, which counts a queued start's age from no
// earlier than it. said is what the arm's reason adds where the floor is later, and "" where it
// is not, so the reason keeps naming the moment the arm names and says where the count began.
func (f stallFloor) count(since time.Time) (from time.Time, said string) {
	if !f.at.After(since) {
		return since, ""
	}
	return f.at, fmt.Sprintf(" That time is counted from the end of pause %d at %s, which held the project.",
		f.pause, f.at.UTC().Format(time.RFC3339))
}

// ArchitectStallArms returns each root's current arms in reading order. The state route
// reads them in its own read-only snapshot, without checking marks or registration.
// It serves `architectStalls`, which `legion state` prints whether or not anyone was told.
//
// It reads the record as the passes before it committed it, which is what the next pass reads
// before its sends: a start an earlier pass wrote is a queued start here, and the second arm reads
// it so (workflow.ArchitectRelaunchOf).
//
// While the project is paused it answers no arm and reads nothing past the pause, which it reads
// once, first, with the floor it hands the arms (readStallFloor). The pause has stopped every
// architect an arm would name, and holds every start and task the daemon would send one, so no
// arm says anything of the architect, and `legion state` lists no stall the pause made. After the
// resume it reads the arms as the pass does: from no earlier than the pause's end (stallFloor),
// with no time counted by the first arm while an architect waits for its launch in the resume's
// wave of launches, and with the third counting from no earlier than the let-out of a launch the
// pause held, and than the first confirmation of the architect's entry where there is one, as
// the stuck clocks start at each launch's let-out (decision 14 and departure 2 of
// dispatch://INFRA-3759).
func (a *Admission) ArchitectStallArms(ctx context.Context, tx pgx.Tx) (map[string][]record.ArchitectStallArm, error) {
	stalls, err := a.readArchitectStalls(ctx, tx, "")
	if err != nil || len(stalls) == 0 {
		return nil, err
	}
	arms := make(map[string][]record.ArchitectStallArm, len(stalls))
	for _, stall := range stalls {
		arms[stall.root.Key] = append(arms[stall.root.Key], stall.arm)
	}
	return arms, nil
}

// ArchitectStallArmsOf is ArchitectStallArms of the one root key, in its order, and none for an
// issue that is no root or holds no arm: what one issue's record serves as its `architectStalls`
// (internal/daemon's source.Record). Its reading is cut to that root's own architect
// (readSlotHolders' architectOf): its architect entry and the run of its architect's
// token alone, so the record reads no claim of another slot holder. A root's arms come from its
// own architect alone (architectStalls), so the arms equal the root's entry in ArchitectStallArms.
func (a *Admission) ArchitectStallArmsOf(ctx context.Context, tx pgx.Tx, key string) ([]record.ArchitectStallArm, error) {
	stalls, err := a.readArchitectStalls(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	var arms []record.ArchitectStallArm
	for _, stall := range stalls {
		if stall.root.Key == key {
			arms = append(arms, stall.arm)
		}
	}
	return arms, nil
}

// readArchitectStalls is the stall reading of ArchitectStallArms and ArchitectStallArmsOf: the
// pause and its floor first (readStallFloor), and none while the project is paused, then the
// project's records (reread), the slot holders (readSlotHolders) and the arms (architectStalls),
// with no mark read. root, where it is not "", cuts the reading to that one root's architect, and
// answers none, reading no holder, where the records hold no root of that key; "" reads every
// root.
func (a *Admission) readArchitectStalls(ctx context.Context, tx pgx.Tx, root string) ([]architectStall, error) {
	floor, paused, err := a.readStallFloor(ctx, tx)
	if err != nil || paused {
		return nil, err
	}
	issues, slots, facts, err := a.reread(ctx, tx)
	if err != nil {
		return nil, err
	}
	if root != "" {
		at := slices.IndexFunc(issues, func(issue record.Issue) bool { return issue.Key == root })
		if at < 0 || !claim.IsTreeRoot(root, issues[at].Tree) {
			return nil, nil
		}
	}
	read, err := a.readSlotHolders(ctx, tx, issues, slots, facts, root)
	if err != nil {
		return nil, err
	}
	return a.architectStalls(ctx, tx, read, facts, floor, true)
}

// remindOverdueDesigns writes all marks in one statement and queues an architect reminder
// for each fresh mark. The mark prevents repeats within the same root and run.
func (a *Admission) remindOverdueDesigns(ctx context.Context, tx pgx.Tx, stalls []architectStall) error {
	if len(stalls) == 0 {
		return nil
	}
	told, err := a.store.TellArchitectsStalled(ctx, tx, stallMarks(stalls))
	if err != nil {
		return err
	}
	for i, stall := range stalls {
		if !told[i] {
			continue
		}
		reason := stall.arm.Words() + ": " + stall.why
		payload := record.Notice{Kind: record.DesignReportOverdueNotice, Role: claim.RoleArchitect, Reason: reason}
		if err := a.enqueue(ctx, tx, stall.root.Key, payload, stall.at); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			a.log.Warn("admission: queued an overdue design report reminder",
				"issue", stall.root.Key, "phase", stall.root.Phase, "generation", stall.root.TreeRun(), "reason", reason)
		})
	}
	return nil
}

// architectTookNothing is the first arm: the architect's claim holds the task of the entry its
// phases row names (row), of the root's run, no turn of the claim has confirmed it, and it has
// stood so more than workflow.StrandedReleaseWake since the moment the arm counts it from
// (tookNothingSince): while the claim's agent is up to take a prompt, the later of when a task of
// that entry was first queued to the claim and that agent's last ready; for a task no let-go took
// back, held by a claim that is suspended, failed or retired, when that task was first queued;
// and in every case no earlier than the end of the project's latest pause (floor). While the
// claim's agent is not up, which is where a launch the wake pacing has parked stands, it counts
// nothing. Only the current entry's task for the claim's own role and generation can count.
// An unconfirmed task taken back from its turn counts from the relaunched agent's readiness.
// Roots outside the sweep's reach cannot owe the task this arm reads (architectServed).
func (a *Admission) architectTookNothing(ctx context.Context, tx pgx.Tx, root record.Issue, row record.PhaseEntry,
	run record.RoleRun, floor stallFloor, now time.Time,
) (bool, error) {
	held := run.Claim
	if held == nil || held.Pending == nil {
		return false, nil
	}
	task := held.Pending
	if task.Entry == 0 || task.Role != "" || task.Entry != row.Entry || task.Generation != root.TreeRun() || !task.ConfirmedAt.IsZero() ||
		task.QueuedAt.IsZero() {
		return false, nil
	}
	queued := firstQueued(*held)
	since, counted := tookNothingSince(*held, queued)
	if !counted {
		return false, nil
	}
	if floor.at.After(since) {
		since = floor.at
	}
	if now.Sub(since) <= workflow.StrandedReleaseWake {
		return false, nil
	}
	return a.architectServed(ctx, tx, root, row, run)
}

// tookNothingSince is the moment the first arm counts the pending task of held from, given when
// a task of that task's entry was first queued to the claim (queued, firstQueued), and false
// where it counts nothing of the task at this reading. held holds a pending task.
//
// The arm counts only time in which the architect could have taken the task. A claim's agent can
// take a prompt in the states ready, working and idle (supervise.SaidReady). A claim enters them
// only through its agent's ready (supervise's ready, the one move out of registered into ready),
// which writes the claim's last ready (record.RoleClaim.LastReady) on every launch, a relaunch's
// included. So in those states the task is counted from the later of its entry's first queueing
// and that ready: a task the agent has been able to take for more than the bound with no turn
// confirming it raises the arm. A task first queued while the agent was up is counted from that
// queueing, and one queued before a relaunch is counted from the relaunched agent's ready.
//
// In queued, launch_uncertain, launching, shim_connected and registered no agent is up to take a
// prompt, so the task counts nothing. A launch the wake pacing has parked stands there
// (supervise's waitOnMachine persists the claim launching), and the pacing lets launches out at
// its rate (worker_wakes_per_minute, 8 by default, one every 7.5 seconds). After a pause, the
// resume lets every launch the pause held out through it, so an architect ninety launches back
// waits about eleven minutes for its own, past the bound. Counted through that wait, its task
// would raise the arm before its agent was up, about a stall the resume's queue made, and spend
// the arm's one mark for the run. A wave of wakes no pause held queues launches the same way, and
// the rule is the same for it.
//
// A task a let-go took back from a turn (supervise.Delivery.Interrupted) is one a turn of the
// architect did confirm. Every relaunch takes the claim's task back so (supervise's
// Machine.interrupted): a death, an out-of-memory kill, the stale-plugin relaunch, a repoint, the
// stall backstop and a held suspension's deadline. The take-back keeps the task's id and its
// QueuedAt, clears its confirmation and marks it, and the task waits for the relaunch to
// send it again, whose ready counts it again. The mark is never cleared, so a task a later refusal
// takes back again is still counted from that ready, which is then the later moment anyway. In
// suspended, failed and retired such a task counts nothing: a suspended claim has no process, and
// its task waits for the resume, whose ready counts it again; a failed or a retired claim has no
// process either, and no start reaches it without a relaunch, which is the second arm's reading.
//
// A task no let-go took back, held by a suspended, failed or retired claim, is counted from the
// first queueing of its entry: no turn ever confirmed it, so the architect took nothing of it,
// and a failed claim that holds it raises the second arm beside this one.
//
// The first queueing of the entry is the moment rather than the task's own queueing where the
// entry was queued before: a task retired unconfirmed puts its entry back (supervise's
// retirePending), the sweep sends that entry again, and the new delivery is queued at the moment
// of that send. Counted from it, an architect that has left the entry's work untaken past the
// bound would have its count started again at every send.
func tookNothingSince(held record.RoleClaim, queued time.Time) (time.Time, bool) {
	switch {
	case supervise.SaidReady(held.State):
		if held.LastReady.After(queued) {
			return held.LastReady, true
		}
		return queued, true
	case held.Pending.Interrupted:
		return time.Time{}, false
	case supervise.IsGone(held.State):
		return queued, true
	}
	return time.Time{}, false
}

// firstQueued is when a task of the entry of held's pending task was first queued to the claim:
// the queued moment of the claim's handshake where that handshake is of the task's entry and run
// (record.RoleClaim.Handshake, which the claim's machine writes at the first queue of an entry and
// keeps through every later task of it), and the task's own queueing otherwise. held holds a
// pending task.
func firstQueued(held record.RoleClaim) time.Time {
	task, handshake := held.Pending, held.Handshake
	if handshake.Entry == task.Entry && handshake.Generation == task.Generation && !handshake.QueuedAt.IsZero() {
		return handshake.QueuedAt
	}
	return task.QueuedAt
}

// architectClaimUnreachable is the second arm: the root is in the workflow, no start of its run is
// the daemon's next move for its architect (workflow.ArchitectRelaunchOf), and either its
// architect's claim is failed or retired, or the root holds no architect claim at all while the
// work of its entry has stood more than workflow.StrandedReleaseWake. It answers what the record
// says, and "" for a root it does not read. Both stretches of time it reads, a queued start's age
// and the time the work of the entry has stood, are counted from no earlier than the end of the
// project's latest pause (floor): the pause held every start, so none of them could run while it
// stood.
// The arm includes roots waiting on a person. It does not imply that the architect will
// never restart: the answer to that wait queues its next start.
func architectClaimUnreachable(root record.Issue, row record.PhaseEntry, run record.RoleRun, floor stallFloor, now time.Time) bool {
	if !record.InWorkflow(root) {
		return false
	}
	held := run.Claim
	if held != nil && held.State != supervise.StateFailed && held.State != supervise.StateRetired {
		return false
	}
	if workflow.ArchitectRelaunchOf(run, root, floor.at, now) == workflow.RelaunchNext {
		return false
	}
	if held != nil {
		return true
	}
	if row.Entry == 0 || row.RaisedAt.IsZero() {
		return false
	}
	since := row.RaisedAt
	if floor.at.After(since) {
		since = floor.at
	}
	return now.Sub(since) > workflow.StrandedReleaseWake
}

// architectSlowBeforeGate is the third arm: the root stands at phase.Admitted with no step of
// its design gate registered, more than workflow.ArchitectGateWake after the latest of these
// moments: its admission or the moment its architect's entry was last raised, whichever is later
// (since); the end of the project's latest pause (floor), since the pause stopped the architect,
// which could register no step while it stood; the let-out of the launch the latest pause held
// for its architect (letOut, the zero time for none); and, where a turn of its architect has
// confirmed a task of that entry, the moment it first did. It answers what the record says, with
// the moment it counted from, and "" for a root it does not read.
//
// The later of the admission and the raised entry is the issue's own decision. A root a person
// answered after a six hour wait comes back to admitted holding the admission row it has held all
// along, so its admitted moment is six hours old and the bound would be past the moment it
// resumed. The entry its resume raised is what says when the work came back to it. For a first
// admission and for a re-admission the two are one moment, since the promotion that takes the
// slot raises the entry in the same transaction (promoteHolds).
//
// The architect can take no turn of the entry before the wake pacing lets its launch out, and a
// resume lets every launch a pause held out through the pacing, 8 a minute by default. So a root
// the resume's own pass admits, or one whose architect the pause stopped, would otherwise count
// the architect's wait in that queue, about eleven minutes at ninety launches and longer in a
// larger project, against its 90 minutes. Two moments say when that wait ended. An architect
// that confirmed its entry before a pause, and that the pause stopped owing a launch, was let out
// at the stuck clock of its resume of that pause (readPauseLetOuts), which the reservation of
// that launch sets. And the claim's handshake of the entry (record.RoleClaim.Handshake) keeps
// when a turn first confirmed a task of it, which is after the let-out of the launch that turn
// ran in; that moment does not move at a later relaunch, since the handshake keeps the first
// confirmation of an entry that a turn of the worker made (supervise's EntryHandshake).
//
// While the handshake of the row's entry and the root's run holds no confirmation, the arm counts
// from since, the floor and the let-out alone, so the pacing's queue can feed it only then. A
// root whose architect has not confirmed a task of its entry 90 minutes after that moment is one
// where something other than the queue is wrong — a start that never runs, a task of no entry
// held ahead of the entry's, an architect that took nothing — and the arm tells of it.
//
// It reads a root standing at admitted and no other. A root a hand-over carried in stands in a
// phase of the run that carried it, where its tree's work is already running under a phase
// worker, and a gate it has not registered holds nothing up yet.
func architectSlowBeforeGate(root record.Issue, gate record.TreeGate, admittedAt time.Time, row record.PhaseEntry, run record.RoleRun,
	floor stallFloor, letOut, now time.Time,
) string {
	if root.Phase != phase.Admitted || len(gate.Rows) > 0 {
		return ""
	}
	since := admittedAt
	if row.RaisedAt.After(since) {
		since = row.RaisedAt
	}
	if since.IsZero() {
		return ""
	}
	from, counted := floor.count(since)
	if letOut.After(from) {
		from, counted = letOut, fmt.Sprintf(" That time is counted from %s, when the wake pacing let out its architect's launch, which pause %d held.",
			letOut.UTC().Format(time.RFC3339), floor.pause)
	}
	if held := run.Claim; held != nil && row.Entry != 0 && held.Handshake.Entry == row.Entry &&
		held.Handshake.Generation == root.TreeRun() && held.Handshake.ConfirmedAt.After(from) {
		from, counted = held.Handshake.ConfirmedAt, fmt.Sprintf(" That time is counted from %s, when a turn of its architect first confirmed a task of phase entry %d.",
			held.Handshake.ConfirmedAt.UTC().Format(time.RFC3339), row.Entry)
	}
	if now.Sub(from) <= workflow.ArchitectGateWake {
		return ""
	}
	return fmt.Sprintf("%s has stood at admitted since %s with no step of its design gate registered, which is more than %s.%s",
		root.Key, since.UTC().Format(time.RFC3339), workflow.ArchitectGateWake, counted)
}
