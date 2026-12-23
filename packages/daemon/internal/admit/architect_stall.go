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

func (a *Admission) architectStalls(ctx context.Context, tx pgx.Tx, read slotReading, facts record.LineFacts,
	floor stallFloor, includeHandshake bool,
) ([]architectStall, error) {
	letOuts, err := a.readPauseLetOuts(ctx, tx, floor, a.now())
	if err != nil {
		return nil, err
	}
	requiresApproval := len(a.engine.GatedSteps()) > 0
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
		if why := architectSlowBeforeGate(root, facts.Gates[root.Tree], requiresApproval, held.admittedAt, row, run, floor, letOuts[root.Key], now); why != "" {
			stalls = append(stalls, architectStall{root: root, arm: record.ArchitectSlowBeforeGate, why: why, at: now})
		}
	}
	return stalls, nil
}

// A paused architect cannot take work. Do not start its stall clock before the pause ends.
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

func (f stallFloor) count(since time.Time) time.Time {
	if f.at.After(since) {
		return f.at
	}
	return since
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

// The outbox may clear this mark if the root leaves admitted, so the same run can become overdue again.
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
		reason := stall.why
		generation := stall.root.TreeRun()
		payload := record.Notice{Kind: record.DesignGateOverdueNotice, Role: claim.RoleArchitect,
			TreeGeneration: generation, Reason: reason}
		if err := a.enqueue(ctx, tx, stall.root.Key, payload, stall.at); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			a.log.Warn("admission: queued an overdue design gate reminder",
				"issue", stall.root.Key, "phase", stall.root.Phase, "generation", generation, "reason", reason)
		})
	}
	return nil
}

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
	if now.Sub(floor.count(since)) <= workflow.StrandedReleaseWake {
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

// A root waiting on a person queues its architect's next start only once the person answers.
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
	return now.Sub(floor.count(row.RaisedAt)) > workflow.StrandedReleaseWake
}

// A root can resume into admitted without a new admission row; the new entry restarts the deadline.
// Counting from before a paced launch would charge the architect for time it could not take a turn.
func architectSlowBeforeGate(root record.Issue, gate record.TreeGate, requiresApproval bool, admittedAt time.Time, row record.PhaseEntry, run record.RoleRun,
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
	from := floor.count(since)
	if letOut.After(from) {
		from = letOut
	}
	if held := run.Claim; held != nil && row.Entry != 0 && held.Handshake.Entry == row.Entry &&
		held.Handshake.Generation == root.TreeRun() && held.Handshake.ConfirmedAt.After(from) {
		from = held.Handshake.ConfirmedAt
	}
	if now.Sub(from) <= workflow.ArchitectGateWake {
		return ""
	}
	next := "Use the `register_gate` tool to register only the current spec (the latest `spec.md` version). No approval is required."
	if requiresApproval {
		next = "Check the `Design gate steps` line in your prompt. Request missing approval with `dispatch request-approval`. " +
			"For each listed step, register the approved document version with the `register_gate` tool. " +
			"If you register both `verification.md` and `spec.md`, register `verification.md` first."
	}
	return fmt.Sprintf("%s has waited more than %d minutes (since %s) for you to register its design gate. %s",
		root.Key, int(workflow.ArchitectGateWake.Minutes()), from.UTC().Format(time.RFC3339), next)
}
