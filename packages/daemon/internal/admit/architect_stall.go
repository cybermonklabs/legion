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

// The entry pass and its read-only gate share the same architect stall arms
// and recovery decisions. The state route reads only the arms.

// architectStall is a positive arm and the claim and time it was read against.
type architectStall struct {
	root        record.Issue
	token       claim.Token
	held        *record.RoleClaim
	arm         record.ArchitectStallArm
	why         string
	at          time.Time
	unreachable bool
}

// mark is the stall as the mark that keeps its arm to one wake keys it (record.ArchitectStall).
func (s *architectStall) mark() record.ArchitectStall {
	return record.ArchitectStall{Issue: s.root.Key, Tree: s.root.Tree, Generation: s.root.TreeRun(), Arm: s.arm, At: s.at}
}

// architectStalls reads the three arms over the architect of every root of read, in the order
// the holders are read and, for each root, in the order a controller is told them: the architect
// took nothing, its claim cannot be reached, the root is slow before its gate. The domain is the
// selection's (readSlotHolders): a root holding a slot, a root in a phase that keeps none and a
// root released for a wait alike. In accepting, retro or merging the effective review approval
// of the root's head must bind a slot for it to keep one (record.SlotRule.KeepsSlotAt). The first
// two arms read roots with no slot as they read the holders. The third reads a root at admitted
// with no step of its design gate registered, whose slot gives it the admission time its bound
// is weighed from. A root at admitted gives its slot back for a wait only once its gate has
// opened, so the third arm holds for no released root.
// sent names the roots whose architect start this pass wrote (resumeSlottedWorkers), which the
// second arm reads; the sweep's gate and the state pass none, since the gate asks only where the
// pass would send nothing (OwesEntryWork) and the state reads what the passes before it
// committed (ArchitectStallArms). Each root's arms are read at that root's own reading of the
// clock.
//
// floor is the floor of the project's stall reading (stallFloor), which each caller reads once
// with the project's pause (readStallFloor) and hands in, so this reads no pause of its own. No
// caller asks it while the project is paused (promoteHolds, convergeEntries, OwesEntryWork,
// ArchitectStallArms): the pause has stopped every architect an arm would name and holds every
// start and task the daemon would send one, and the passes that tell the controller do not run
// then. After a pause, each arm whose bound is a stretch of time counts it from no earlier than
// the end of the latest pause (floor). The first arm counts no time while the architect's launch
// waits in the wake pacing (tookNothingSince). The third counts from no earlier than the
// architect's last ready after that pause's end, and, once the architect has confirmed a task of
// its entry, from no earlier than that confirmation (architectSlowBeforeGate).
func (a *Admission) architectStalls(ctx context.Context, tx pgx.Tx, read slotReading, facts record.LineFacts,
	floor stallFloor, sent map[string]bool,
) ([]architectStall, error) {
	var stalls []architectStall
	for _, held := range read.holders {
		if held.role != claim.RoleArchitect {
			continue
		}
		root, run := held.issue, read.runs[held.token]
		row := read.architects[root.Key]
		now := a.now()
		took, err := a.architectTookNothing(ctx, tx, root, row, run, floor, now)
		if err != nil {
			return nil, err
		}
		unreachable := architectClaimUnreachable(root, row, run, sent[root.Key], floor, now)
		for _, arm := range []struct {
			arm record.ArchitectStallArm
			why string
		}{
			{record.ArchitectTookNothing, took},
			{record.ArchitectClaimUnreachable, unreachable},
			{record.ArchitectSlowBeforeGate, architectSlowBeforeGate(root, facts.Gates[root.Tree], held.admittedAt, row, run, floor, now)},
		} {
			if arm.why != "" {
				stalls = append(stalls, architectStall{root: root, token: held.token, held: run.Claim,
					arm: arm.arm, why: arm.why, at: now, unreachable: unreachable != ""})
			}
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
// names and this one. Without it, the resume's own pass (internal/daemon's applyResumePass) would
// tell the controller of each stall the pause made, and spend the arm's one mark for the run on it
// (record.Store.TellArchitectsStalled).
//
// The floor alone leaves the resume's wave of launches counted: the resume lets each launch out
// through the wake pacing, and an architect far back in the wave waits longer than the first arm's
// bound before its own launch. So the first arm counts nothing while the architect's agent is not
// up (tookNothingSince), and the third counts from no earlier than the architect's last ready
// after the pause's end and, once the architect has confirmed its entry's task, than that first
// confirmation (architectSlowBeforeGate).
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

// ArchitectStallArms is, by root key, every arm of the stall reading that holds for that root's
// own architect now, in the order a controller is told them, and nothing for a root no arm holds
// for. It is the reading the admission pass makes before it wakes the controller — the same
// reads of the project (reread), the same holders (readSlotHolders) and the same arms
// (architectStalls) — and it reads nothing of the marks, of the controller's registration or of
// a wake, so an arm is in the answer whether or not the controller was told of it. It writes
// nothing, so the state route asks it in its own read-only snapshot (internal/daemon's
// source.State), which serves the answer as each root's `architectStalls`
// (api.Issue.ArchitectStalls) and is what `legion state`'s plain line prints.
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
	return a.architectStalls(ctx, tx, read, facts, floor, nil)
}

type architectStallDecision struct {
	recovery record.RecoveryCase
	due      record.RecoveryDue
	step     int
	refusal  string
}

func (a *Admission) architectStallDue(ctx context.Context, tx pgx.Tx, stall *architectStall) (architectStallDecision, error) {
	today := architectStallDecision{due: record.DueAsToday}
	if stall.held == nil {
		return today, nil
	}
	var recovery record.RecoveryCase
	switch stall.arm {
	case record.ArchitectTookNothing:
		switch {
		case stall.held.State == supervise.StateWorking:
			// The state can report the untaken task, but a live turn needs no recovery or notice.
			return architectStallDecision{}, nil
		case stall.held.State == supervise.StateFailed, stall.unreachable:
			// One fresh session under claim-unreachable, not a second ladder.
			return architectStallDecision{}, nil
		}
		recovery = record.RecoveryTookNothing
	case record.ArchitectClaimUnreachable:
		recovery = record.RecoveryClaimUnreachable
	default:
		return today, nil
	}
	if stall.root.AwaitingPerson() {
		return today, nil
	}
	members, err := a.store.TreeIssues(ctx, tx, stall.root.Tree)
	if err != nil {
		return architectStallDecision{}, err
	}
	hold := record.RecoveryHeld(stall.root, members, record.RecoveryStops{})
	if hold.MissingRoot != "" && a.recoveryRootMissing != nil {
		a.recoveryRootMissing(stall.root.Key, hold.MissingRoot)
	}
	if hold.Held() {
		return architectStallDecision{}, nil
	}
	mark, found, err := a.store.RecoveryMark(ctx, tx, stall.token, recovery)
	if err != nil {
		return architectStallDecision{}, err
	}
	due, step := record.StallDue(recovery, mark, found, stall.at, workflow.NoTurnBound)
	decision := architectStallDecision{recovery: recovery, due: due, step: step}
	if mark.Outcome == record.RecoveryRefused {
		decision.refusal = mark.Refusal
	}
	return decision, nil
}

// owesArchitectStallWork reads the same decisions without writing a mark or
// asking for a sweep when a notice cannot be sent.
func (a *Admission) owesArchitectStallWork(ctx context.Context, tx pgx.Tx, stalls []architectStall) (bool, error) {
	var legacy []record.ArchitectStall
	var ladderNotice bool
	for i := range stalls {
		stall := &stalls[i]
		decision, err := a.architectStallDue(ctx, tx, stall)
		if err != nil {
			return false, err
		}
		switch decision.due {
		case record.DueStep:
			return true, nil
		case record.DueNotice:
			ladderNotice = true
		case record.DueAsToday:
			legacy = append(legacy, stall.mark())
		}
	}
	if !ladderNotice && len(legacy) == 0 {
		return false, nil
	}
	session, err := a.store.ControllerSession(ctx, tx, a.project)
	if err != nil || session == "" {
		return false, err
	}
	if ladderNotice {
		return true, nil
	}
	return a.store.ArchitectStallsUntold(ctx, tx, legacy)
}

type architectStallNotice struct {
	stall    *architectStall
	recovery record.RecoveryCase
	refusal  string
}

// wakeStalledArchitects queues due steps even without a registered controller.
// A notice and its marks wait for a controller.
func (a *Admission) wakeStalledArchitects(ctx context.Context, tx pgx.Tx, stalls []architectStall) error {
	var notices []architectStallNotice
	for i := range stalls {
		stall := &stalls[i]
		decision, err := a.architectStallDue(ctx, tx, stall)
		if err != nil {
			return err
		}
		switch decision.due {
		case record.DueStep:
			var failedLaunch uint64
			if decision.recovery == record.RecoveryClaimUnreachable {
				failedLaunch = stall.held.Launch
			}
			if err := record.EnqueueRecovery(ctx, tx, a.store, stall.root, stall.token, claim.RoleArchitect,
				decision.recovery, decision.step, failedLaunch, stall.at); err != nil {
				return err
			}
		case record.DueNotice:
			notices = append(notices, architectStallNotice{stall: stall, recovery: decision.recovery, refusal: decision.refusal})
		case record.DueAsToday:
			notices = append(notices, architectStallNotice{stall: stall})
		}
	}
	return a.writeArchitectStallNotices(ctx, tx, notices)
}

// TellRefusedArchitectRecovery records the notice for a refused final stall
// step in the transaction that finished the step. It is not for a guard refusal.
func (a *Admission) TellRefusedArchitectRecovery(ctx context.Context, tx pgx.Tx, issue record.Issue, token claim.Token,
	recovery record.RecoveryRef, refusal string, at time.Time,
) error {
	var arm record.ArchitectStallArm
	switch recovery.Case {
	case record.RecoveryTookNothing:
		arm = record.ArchitectTookNothing
	case record.RecoveryClaimUnreachable:
		arm = record.ArchitectClaimUnreachable
	default:
		return fmt.Errorf("%s recovery is not an architect stall", recovery.Case)
	}
	if recovery.Step != len(record.RecoveryLadder(recovery.Case)) {
		return fmt.Errorf("cannot tell the controller of non-final %s recovery step %d", recovery.Case, recovery.Step)
	}
	if issue.AwaitingPerson() {
		return nil
	}
	stall := architectStall{root: issue, token: token, arm: arm,
		why: fmt.Sprintf("the architect of %s remains stalled.", issue.Key), at: at}
	return a.writeArchitectStallNotices(ctx, tx, []architectStallNotice{{stall: &stall, recovery: recovery.Case, refusal: refusal}})
}

// The recovery mark gates a ladder notice. The arm mark only gates a legacy
// notice, but both kinds leave it behind so a later pass stays quiet.
func (a *Admission) writeArchitectStallNotices(ctx context.Context, tx pgx.Tx, notices []architectStallNotice) error {
	if len(notices) == 0 {
		return nil
	}
	session, err := a.store.ControllerSession(ctx, tx, a.project)
	if err != nil || session == "" {
		return err
	}
	marks := make([]record.ArchitectStall, 0, len(notices))
	writable := notices[:0]
	for _, notice := range notices {
		stall := notice.stall
		if notice.recovery != "" {
			won, err := a.store.SpendRecovery(ctx, tx, stall.token, notice.recovery, stall.at)
			if err != nil {
				return err
			}
			if !won {
				continue
			}
		}
		marks = append(marks, stall.mark())
		writable = append(writable, notice)
	}
	told, err := a.store.TellArchitectsStalled(ctx, tx, marks)
	if err != nil {
		return err
	}
	for i, notice := range writable {
		if notice.recovery == "" && !told[i] {
			continue
		}
		stall := notice.stall
		reason := stall.arm.Words() + ": " + stall.why
		switch notice.recovery {
		case record.RecoveryTookNothing:
			reason += " The daemon's recovery steps were compaction and a fresh session."
		case record.RecoveryClaimUnreachable:
			reason += " The daemon's recovery step was a fresh session."
		}
		if notice.refusal != "" {
			reason += " The fresh session was refused: " + notice.refusal + "."
		}
		// Each arm of each issue gets its own row; the project-wide pending
		// check in wakeController would hide other arms and other issues.
		if err := a.enqueue(ctx, tx, stall.root.Key, record.ControllerNotice{Kind: record.ArchitectStalledNotice,
			Role: claim.RoleArchitect, Reason: reason}, stall.at); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			a.log.Warn("admission: the controller was told a root's architect has stalled",
				"issue", stall.root.Key, "arm", string(stall.arm), "phase", stall.root.Phase,
				"generation", stall.root.TreeRun(), "reason", reason)
		})
	}
	return nil
}

// architectTookNothing is the first arm: the architect's claim holds the task of the entry its
// phases row names (row), of the root's run, no turn of the claim has confirmed it, and it has
// stood so more than workflow.NoTurnBound since the moment the arm counts it from
// (tookNothingSince): while the claim's agent is up to take a prompt, the later of when a task of
// that entry was first queued to the claim and that agent's last ready; for a task no let-go took
// back, held by a claim that is queued or failed, when that task was first queued;
// and in every case no earlier than the end of the project's latest pause (floor). While the
// claim's agent is not up, which is where a launch the wake pacing has parked stands, it counts
// nothing. The pause keeps such a task unsent (supervise's sendPending), and stops at its ready
// an architect launched before the task went, so the task stands pending, unconfirmed and not
// taken back, through the whole pause. It answers what the record says, and "" for a root it does
// not read.
//
// The task is read as the delivery of the entry the row names, of the root's generation, which is
// R7's "its entry's task" (dispatch://INFRA-2614), and no other. A task of an earlier run, or of
// an entry the row has moved past, that carries an entry is one the row has superseded: the
// sweep's send passes over it and writes the start of the row's entry, whose task takes its place
// in the claim's hands (workflow.ArchitectStartPending), so it is no work the architect failed to
// take. The arms are read after the pass's sends, from the reading made before them, so an arm
// that read such a task — the task of the entry the claim was given, say, with the row above it —
// would tell the controller that the daemon writes no second start in the very pass that writes
// it. A task of no entry, an operator's own or a wake's, is no entry's task either, so this arm
// reads nothing of it, while the sweep holds the start back behind it until a turn takes it, and
// neither is a task of a role other than the claim's own (supervise.Delivery.Role), whose entry is
// numbered among that role's entries and is no entry of the architect's row however alike the two
// numbers read. A task of the row's own entry is one the claim was given that entry with
// (supervise's queue), so the sweep writes nothing for it (workflow.OwedEntry) and the wake is the
// one thing left. The
// claim's handshake of that entry (supervise.Claim.Handshake) holds the two times the state shows
// beside the two numbers (api.Issue.EntryQueuedAt), and its queued time is the first queueing
// this arm counts from.
//
// The root must also be one the sweep serves (architectServed): no root outside the reach is
// sent an architect's task at all, so none can have failed to take one, and a root that cannot
// hear is one nothing a controller does reaches, so it raises nothing, while one that could not
// hear earlier and can now raises the arm, because the task it was owed never arrived. The reach
// is read over the entry the architect's row names (row) and the run, as the sweep's send reads
// it, so the arm reads the roots the rule of R5 reaches and no others, as R7 says. Those
// readings are asked last, so a root whose claim holds no such task costs no read.
func (a *Admission) architectTookNothing(ctx context.Context, tx pgx.Tx, root record.Issue, row record.PhaseEntry,
	run record.RoleRun, floor stallFloor, now time.Time,
) (string, error) {
	held := run.Claim
	if held == nil || held.Pending == nil {
		return "", nil
	}
	task := held.Pending
	if task.Entry == 0 || task.Role != "" || task.Entry != row.Entry || task.Generation != root.TreeRun() || !task.ConfirmedAt.IsZero() ||
		task.QueuedAt.IsZero() {
		return "", nil
	}
	queued := firstQueued(*held)
	since, counted := tookNothingSince(*held, queued)
	if !counted {
		return "", nil
	}
	from, floored := floor.count(since)
	if now.Sub(from) <= workflow.NoTurnBound {
		return "", nil
	}
	served, err := a.architectServed(ctx, tx, root, row, run)
	if err != nil || !served {
		return "", err
	}
	unconfirmed := "No turn of that claim has confirmed it."
	switch {
	case task.Interrupted:
		unconfirmed = fmt.Sprintf("A let-go of the claim's process took it back from a turn of it, and no turn has confirmed it since %s, "+
			"the later of its first queueing and the moment the claim's relaunched agent was ready.", since.UTC().Format(time.RFC3339))
	case since.After(queued):
		unconfirmed = fmt.Sprintf("No turn of that claim has confirmed it since %s, when the claim's agent was last ready to take it.",
			since.UTC().Format(time.RFC3339))
	}
	return fmt.Sprintf("the task of phase entry %d was first queued to the architect's claim of %s at %s. %s%s The root stands at %s. The daemon writes no second start while that task stands.",
		task.Entry, root.Key, queued.UTC().Format(time.RFC3339), unconfirmed, floored, root.Phase), nil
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
// In launching, shim_connected and registered a launch is under way and no
// agent is up to take a prompt yet, so the task counts nothing. A launch the wake pacing has
// parked stands there (supervise's waitOnMachine persists the claim launching), and the pacing
// lets launches out at its rate (worker_wakes_per_minute, 8 by default, one every 7.5 seconds).
// After a pause, the resume lets every launch the pause held out through it, so an architect
// ninety launches back waits about eleven minutes for its own, past the bound. Counted through
// that wait, its task would raise the arm before its agent was up, about a stall the resume's
// queue made, and spend the arm's one mark for the run. A wave of wakes no pause held queues
// launches the same way, and the rule is the same for it.
//
// A task a let-go took back from a turn (supervise.Delivery.Interrupted) is one a turn of the
// architect did confirm. Every relaunch takes the claim's task back so (supervise's
// Machine.interrupted): a death, an out-of-memory kill, the stale-plugin relaunch, a repoint and
// the stall backstop. The take-back keeps the task's id and its
// QueuedAt, clears its confirmation and marks it, and the task waits for the relaunch to
// send it again, whose ready counts it again. The mark is never cleared, so a task a later refusal
// takes back again is still counted from that ready, which is then the later moment anyway. In
// a queued or a failed claim such a task counts nothing: neither has a process,
// and no start reaches it without a launch, whose ready counts it again or, for a failed
// claim, the second arm's reading.
//
// A task no let-go took back, held by a queued or failed claim, is counted from the
// first queueing of its entry: no turn ever confirmed it, so the architect took nothing of it,
// and a failed claim that holds it raises the second arm beside this one. A queued claim runs no
// process and no launch of it is under way, which is where every end of a session leaves a claim
// (a pause's, a backlog's), so its task stands untaken until something starts the claim.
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
	case supervise.IsGone(held.State), held.State == supervise.StateQueued:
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
// architect's claim is failed, or the root holds no architect claim at all while the work of its
// entry has stood more than workflow.NoTurnBound. A queued claim with a session — its session
// ended, kept, still holding its role — is reachable: a message to it queues an ordinary start of
// its run (workflow's wakeRow), which wakes it (Main's ruling on INFRA-3570, 2026-12-18). So the
// arm names such a claim only once that wake has failed: a start of its run has run against it and
// ended without success, refused or unable to start (workflow.RelaunchFailing); a launch that fails
// after its spawn leaves the claim failed, which the failed case reads. It answers what the record
// says, and "" for a root it does not read. Both stretches of time it reads, a queued start's age
// and the time the work of the entry has stood, are counted from no earlier than the end of the
// project's latest pause (floor): the pause held every start, so none of them could run while it
// stood.
//
// workflow.ArchitectRelaunchOf decides which start of the run is the daemon's next move, and the
// pass's own start (sent) is one too. The arm waits while such a start stands because the
// outbox's start of a failed or a queued claim relaunches it, on the session it kept, or a new
// one once supervise's Machine.forgetSession has dropped that (an architect's start asks for no
// new session): a
// controller woken for that claim would take `fresh_session`, which discards the session that
// start resumes, and the mark the wake writes would leave a real failure later in the run waking
// nobody. Every re-admission of a closed tree makes that shape, since the linger's end ends the
// architect's session, leaving its claim queued, and the promotion queues its start in the same
// pass that reads this arm. A
// claim whose start has run against it and failed, or whose start has stood owed past the bound,
// is the failure no further send cures, which R7's second arm names (the architect's reading of R7
// at dispatch://INFRA-2614, measured by its tester on the whole daemon).
//
// A root waiting on a person is in the workflow, holding its slot through the wait
// (record.KeepsSlot), so the arm reads it as it reads any root, and its reason says that it waits.
// The daemon queues no start of its architect while it waits, since the sweep's reach leaves such
// a root out (workflow.ArchitectAtWork), and the answer to the wait queues the next one
// (workflow.Engine.ResumeAwaitedRoot), which the outbox runs against a failed claim with a retry
// and against a queued one with its workspace provisioned again and a relaunch. Until that answer
// no send cures the claim, so the controller is told the tree has no architect that can run while
// it waits.
//
// The waiting notice uses the arm's once-per-run mark. An answer does not change
// the run. If the start the answer queues also fails, the daemon can run the
// recovery ladder and tell the controller its outcome regardless of that mark.
//
// The reason of a claim says which case holds: the start of its run has run against it and left
// it failed or queued, or no start of its run queued inside the bound waits to relaunch a failed
// one. A root with no claim has no start that ran against a claim, so its reason says only that no
// start queued inside the bound waits to create one.
//
// run is the reading the pass made before its sends, so where the pass itself wrote the start of
// a root with no claim (sent) the wake still stands — a root with no claim that long is stalled
// whatever this pass writes — and its reason says the start was written, rather than that none
// waits.
func architectClaimUnreachable(root record.Issue, row record.PhaseEntry, run record.RoleRun, sent bool, floor stallFloor, now time.Time) string {
	if !record.InWorkflow(root) {
		return ""
	}
	held := run.Claim
	reachable := held != nil && held.State == supervise.StateQueued && held.Session != ""
	if held != nil && held.State != supervise.StateFailed && !reachable {
		return ""
	}
	relaunch := workflow.ArchitectRelaunchOf(run, root, floor.at, now)
	if relaunch == workflow.RelaunchNext || (reachable && relaunch != workflow.RelaunchFailing) {
		// A queued claim a message wakes is reached unless its wake's start has failed.
		return ""
	}
	var waits string
	if root.AwaitingPerson() {
		waits = " The root waits on a person, and the daemon queues the next start of its architect when that wait is answered."
	}
	if held != nil {
		if sent {
			return ""
		}
		if relaunch == workflow.RelaunchFailing {
			return fmt.Sprintf("the architect claim of %s is %s. The start of its run has run against it and left it %s, and the outbox only runs that start again on its backoff. The root stands at %s in the workflow.%s",
				root.Key, held.State, held.State, root.Phase, waits)
		}
		return fmt.Sprintf("the architect claim of %s is %s, no start of its run queued in the last %s waits to relaunch it, and the root stands at %s in the workflow.%s",
			root.Key, held.State, workflow.NoTurnBound, root.Phase, waits)
	}
	if row.Entry == 0 || row.RaisedAt.IsZero() {
		return ""
	}
	from, floored := floor.count(row.RaisedAt)
	if now.Sub(from) <= workflow.NoTurnBound {
		return ""
	}
	queue := "no start of one queued in the last " + workflow.NoTurnBound.String() + " waits to create it"
	if sent {
		queue = "the daemon wrote the start of its architect again in the same transaction as this wake"
	}
	return fmt.Sprintf("%s holds no architect claim at all, and %s. The work of phase entry %d has stood since %s.%s%s",
		root.Key, queue, row.Entry, row.RaisedAt.UTC().Format(time.RFC3339), floored, waits)
}

// architectGateWake is how long a root may stand at phase.Admitted with no step of its design
// gate registered before the controller is told its architect has not moved it
// (architectSlowBeforeGate, record.ArchitectSlowBeforeGate): 90 minutes, above the longest
// healthy time measured, 77 minutes. It is the bound of that arm alone,
// since a root writing its own design has turns of its own to take before it registers
// anything, and the two arms that read a handshake take workflow.NoTurnBound.
const architectGateWake = 90 * time.Minute

// architectSlowBeforeGate is the third arm: the root stands at phase.Admitted with no step of
// its design gate registered, more than architectGateWake after the latest of these
// moments: its admission or the moment its architect's entry was last raised, whichever is later
// (since); the end of the project's latest pause (floor), since the pause stopped the architect,
// which could register no step while it stood; its architect's last ready where it is after that
// pause's end (record.RoleClaim.LastReady); and, where a turn of its architect has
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
// larger project, against its 90 minutes. Two moments say
// when that wait ended. The claim's last ready, which the ready of every launch writes, is when
// its agent was up again after the pause, after the pacing let its launch out; it counts only
// where it is after the pause's end, as a production check's look bound reads it after a pause
// (internal/daemon's lookBoundAfterPause), so a ready the claim made long before does not restart
// the count. And the claim's handshake of the entry (record.RoleClaim.Handshake) keeps when a turn
// first confirmed a task of it, which is after the let-out of the launch that turn ran in; that
// moment does not move at a later relaunch, since the handshake keeps the first confirmation of an
// entry that a turn of the worker made (supervise's EntryHandshake).
//
// While the handshake of the row's entry and the root's run holds no confirmation, the arm counts
// from since, the floor and that ready alone, so the pacing's queue can feed it only then. A
// root whose architect has not confirmed a task of its entry 90 minutes after that moment is one
// where something other than the queue is wrong — a start that never runs, a task of no entry
// held ahead of the entry's, an architect that took nothing — and the arm tells of it.
//
// It reads a root standing at admitted and no other. A root a hand-over carried in stands in a
// phase of the run that carried it, where its tree's work is already running under a phase
// worker, and a gate it has not registered holds nothing up yet.
func architectSlowBeforeGate(root record.Issue, gate record.TreeGate, admittedAt time.Time, row record.PhaseEntry, run record.RoleRun,
	floor stallFloor, now time.Time,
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
	if held := run.Claim; held != nil && floor.pause != 0 && held.LastReady.After(floor.at) && held.LastReady.After(from) {
		from, counted = held.LastReady, fmt.Sprintf(" That time is counted from %s, when its architect's agent was up again after pause %d.",
			held.LastReady.UTC().Format(time.RFC3339), floor.pause)
	}
	if held := run.Claim; held != nil && row.Entry != 0 && held.Handshake.Entry == row.Entry &&
		held.Handshake.Generation == root.TreeRun() && held.Handshake.ConfirmedAt.After(from) {
		from, counted = held.Handshake.ConfirmedAt, fmt.Sprintf(" That time is counted from %s, when a turn of its architect first confirmed a task of phase entry %d.",
			held.Handshake.ConfirmedAt.UTC().Format(time.RFC3339), row.Entry)
	}
	if now.Sub(from) <= architectGateWake {
		return ""
	}
	return fmt.Sprintf("%s has stood at admitted since %s with no step of its design gate registered, which is more than %s.%s",
		root.Key, since.UTC().Format(time.RFC3339), architectGateWake, counted)
}
