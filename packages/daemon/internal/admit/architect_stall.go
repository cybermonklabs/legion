package admit

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type architectStall struct {
	root                    record.Issue
	arm                     record.ArchitectStallArm
	at                      time.Time
	token                   claim.Token
	entry                   record.PhaseEntry
	run                     record.RoleRun
	admittedAt              time.Time
	slotIndex               int
	pause                   stallFloor
	recheck                 bool
	startQueued             bool
	acceptanceRestartFailed bool
}

func (a *Admission) architectStalls(ctx context.Context, tx pgx.Tx, read slotReading, facts record.LineFacts,
	floor stallFloor, sent map[string]bool,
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
		took, err := a.architectTookNothing(ctx, tx, root, row, run, floor, now)
		if err != nil {
			return nil, err
		}
		unreachable, relaunch := architectClaimUnreachable(root, row, run, sent[root.Key], floor, now)
		for _, arm := range []struct {
			arm   record.ArchitectStallArm
			holds bool
		}{
			{record.ArchitectTookNothing, took},
			{record.ArchitectClaimUnreachable, unreachable},
			{record.ArchitectSlowBeforeGate, architectSlowBeforeGate(root, facts.Gates[root.Tree], held.admittedAt, row, run, floor,
				letOuts[root.Key], now)},
		} {
			if arm.holds {
				stalls = append(stalls, architectStall{
					root: root, arm: arm.arm, at: now, token: held.token, entry: row, run: run,
					admittedAt: held.admittedAt, slotIndex: held.slotIndex, pause: floor, startQueued: sent[root.Key],
					recheck: arm.arm == record.ArchitectClaimUnreachable && relaunch == workflow.RelaunchNone && canRecheckArchitect(root, run, facts),
					acceptanceRestartFailed: arm.arm == record.ArchitectClaimUnreachable && root.Phase == phase.Accepting &&
						relaunch == workflow.RelaunchFailing && canRecheckArchitect(root, run, facts),
				})
			}
		}
	}
	return stalls, nil
}

// A pause stops the project's architects, so none of that time counts against their bounds.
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

// ArchitectStallArms shares the admission sweep's stall predicates without spending its marks.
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

const (
	architectStallActionSource  = "architect-stall-action"
	architectStallRecheckSource = "architect-stall-recheck"
)

func (s architectStall) actionKey() string {
	return architectStallKey(s.root, s.arm)
}

func architectStallKey(root record.Issue, arm record.ArchitectStallArm) string {
	return fmt.Sprintf("architect-stall:%s:%s:%d:%s", root.Key, root.Tree, root.TreeRun(), arm)
}

func stallActionKeys(stalls []architectStall) []string {
	keys := make([]string, len(stalls))
	for i, stall := range stalls {
		keys[i] = stall.actionKey()
	}
	return keys
}

func canRecheckArchitect(root record.Issue, run record.RoleRun, facts record.LineFacts) bool {
	c := run.Claim
	if c == nil || c.State != supervise.StateFailed || c.SuspendedBy.Holds() || c.Tree != root.Tree ||
		root.Hold != nil || root.Phase == phase.Held || root.AwaitingPerson() ||
		!record.TreeRuns(root, facts.Lifecycles[root.Key], facts.Gates[root.Key]) {
		return false
	}
	return true
}

// RootArchitectRecoveryPending shares the stall sweep's eligibility and one-recheck fence.
// Keep failure evidence ahead of the recovery's catch-up, but not behind a failed start forever.
func RootArchitectRecoveryPending(ctx context.Context, tx pgx.Tx, records record.Store, root record.Issue, token claim.Token,
	project string, steps []record.DesignStep, now time.Time,
) (bool, error) {
	run, err := records.RoleRun(ctx, tx, token, root, claim.RoleArchitect)
	if err != nil || run.Claim == nil {
		return false, err
	}
	if run.Claim.State != supervise.StateFailed {
		return !record.ClaimEnded(run.Claim.State), nil
	}
	roots := []record.Issue{root}
	lifecycles, err := record.ReadLifecycles(ctx, tx, records, project, roots)
	if err != nil {
		return false, err
	}
	gates, err := record.ReadTreeGates(ctx, tx, records, roots, steps)
	if err != nil || !canRecheckArchitect(root, run, record.LineFacts{Lifecycles: lifecycles, Gates: gates}) {
		return false, err
	}
	pause, found, err := store.OpenOrLastPauseTx(ctx, tx, root.Project)
	if err != nil {
		return false, err
	}
	if found && !pause.Ended() {
		return true, nil
	}
	switch workflow.ArchitectRelaunchOf(run, root, pause.EndedAt, now) {
	case workflow.RelaunchNext:
		return true, nil
	case workflow.RelaunchNone:
		if root.ReleasedForWaitAt == nil && !record.MainRule.InSlotlessPhase(root) {
			// A root that needs a slot is outside the sweep until it takes one.
			var slotted bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from slots where issue = $1)`, root.Key).Scan(&slotted); err != nil || !slotted {
				return false, err
			}
		}
		key := architectStallKey(root, record.ArchitectClaimUnreachable)
		spent, err := records.Processed(ctx, tx, architectStallRecheckSource, key)
		if err != nil || spent {
			return false, err
		}
		terminal, err := records.Processed(ctx, tx, architectStallActionSource, key)
		return !terminal, err
	default:
		return false, nil
	}
}

func (a *Admission) handleArchitectStalls(ctx context.Context, tx pgx.Tx, stalls []architectStall) error {
	if len(stalls) == 0 {
		return nil
	}
	keys := stallActionKeys(stalls)
	acted, err := record.ArchitectStallActions(ctx, tx, architectStallActionSource, keys)
	if err != nil {
		return err
	}
	for i := range stalls {
		stall := &stalls[i]
		key := keys[i]
		if !acted[key] && stall.recheck {
			fresh, err := a.store.MarkProcessed(ctx, tx, architectStallRecheckSource, key)
			if err != nil {
				return err
			}
			if fresh {
				if err := a.enqueue(ctx, tx, stall.root.Key, record.SuperviseRequest{
					Op: "start", Tree: stall.root.Tree, Role: claim.RoleArchitect,
					Generation: stall.root.TreeRun(), RecheckFailedLaunch: &stall.run.Claim.Launch,
				}, stall.at); err != nil {
					return err
				}
				// Give the preserved session one retry before recording that it is unreachable.
				continue
			}
		}
		if stall.acceptanceRestartFailed {
			if err := workflow.EnqueueAcceptanceParkAsk(ctx, a.store, tx, stall.root, stall.at); err != nil {
				return err
			}
		}
		if acted[key] {
			continue
		}
		fresh, err := a.store.MarkProcessed(ctx, tx, architectStallActionSource, key)
		if err != nil {
			return err
		}
		if !fresh {
			continue
		}
		if err := a.actOnArchitectStall(ctx, tx, stall, key); err != nil {
			return err
		}
	}
	return nil
}

func (a *Admission) actOnArchitectStall(ctx context.Context, tx pgx.Tx, stall *architectStall, key string) error {
	notice := record.Notice{Kind: record.ArchitectStalledNotice, Role: claim.RoleArchitect, Phase: stall.root.Phase}
	if stall.arm == record.ArchitectSlowBeforeGate {
		notice.Reason = fmt.Sprintf("The root entered slot %d at %s. It has no registered design gate. "+
			"Check the gate through the existing phase entry. %s", stall.slotIndex, stallTime(stall.admittedAt), stall.evidence())
		return a.enqueue(ctx, tx, stall.root.Key, notice, stall.at)
	}
	kind := "architect-took-nothing"
	if stall.arm == record.ArchitectClaimUnreachable {
		kind = "architect-unreachable"
		notice.Reason = "The root architect is unreachable. " + stall.evidence()
		if c := stall.run.Claim; c != nil {
			startRow := c.LastStartRow
			for _, q := range stall.run.Queued {
				if launch := q.Request.RecheckFailedLaunch; launch != nil && *launch == c.Launch && q.Attempts > 0 {
					startRow = q.ID
				}
			}
			cause, failure, startError, err := record.ArchitectStallFailure(ctx, tx, stall.token, c.Launch, startRow)
			if err != nil {
				return err
			}
			if cause != nil && *cause != "" {
				notice.Reason += fmt.Sprintf(" Failure cause: %q.", *cause)
			}
			if failure != nil && *failure != "" {
				notice.Reason += fmt.Sprintf(" Claim failure: %q.", storetext.FarSideError(*failure))
			}
			if startError != nil && *startError != "" {
				notice.Reason += fmt.Sprintf(" Start row %d reported %q.", startRow, storetext.FarSideError(*startError))
			}
		}
	} else {
		notice.Reason = "The architect has not confirmed the pending task. Do not send a second task. " + stall.evidence()
		at, request, sendError, err := record.ArchitectStallReceipt(ctx, tx, stall.token, stall.run.Claim.Pending.ID)
		if err != nil {
			return err
		}
		if at != nil {
			notice.Reason += fmt.Sprintf(" Delivery receipt: %s.", stallTime(*at))
			if request != nil && *request != "" {
				notice.Reason += fmt.Sprintf(" Send request: %q.", *request)
			}
		}
		if sendError != nil && *sendError != "" {
			notice.Reason += fmt.Sprintf(" Last send error: %q.", storetext.FarSideError(*sendError))
		}
	}
	notice.Claim = stall.token
	_, err := a.store.RecordOperatorFault(ctx, tx, record.OperatorFault{
		Kind: kind, Issue: stall.root.Key, Dedupe: key, Evidence: record.ControllerNotice(notice),
		OpenedAt: stall.at,
	}, true)
	return err
}

func (s architectStall) evidence() string {
	text := fmt.Sprintf("Root %s, tree run %d, Dispatch sequence %d. Architect phase entry %d, raised at %s.",
		s.root.Key, s.root.TreeRun(), s.root.LastDispatchSeq, s.entry.Entry, stallTime(s.entry.RaisedAt))
	if s.root.AwaitingPerson() {
		text += " The root waits for a person's answer."
	}
	if s.startQueued {
		text += " This pass queued the existing entry's start."
	}
	if s.pause.pause != 0 {
		text += fmt.Sprintf(" Project pause %d ended at %s.", s.pause.pause, stallTime(s.pause.at))
	}
	if c := s.run.Claim; c != nil {
		text += fmt.Sprintf(" Claim %s is %s at launch %d. Last ready: %s. Last contact: %s. Last start row: %d.",
			s.token, c.State, c.Launch, stallTime(c.LastReady), stallTime(c.Step.LastStep()), c.LastStartRow)
		if p := c.Pending; p != nil {
			text += fmt.Sprintf(" Delivery %s queued at %s. Current confirmation: %s. Interrupted: %t.",
				p.ID, stallTime(p.QueuedAt), stallTime(p.ConfirmedAt), p.Interrupted)
		}
		if c.Handshake.Entry == s.entry.Entry && c.Handshake.Generation == s.root.TreeRun() {
			text += fmt.Sprintf(" First entry queue: %s. First confirmed turn: %s.", stallTime(c.Handshake.QueuedAt), stallTime(c.Handshake.ConfirmedAt))
		}
	} else {
		text += " No architect claim is stored."
	}
	for _, row := range s.run.Queued {
		if r := row.Request; r.Op == "start" && r.Tree == s.root.Tree && r.Generation == s.root.TreeRun() {
			text += fmt.Sprintf(" Start row %d has %d unsuccessful attempts. In progress: %t.", row.ID, row.Attempts, row.Running)
		}
	}
	return text
}

func stallTime(t time.Time) string {
	if t.IsZero() {
		return "not recorded"
	}
	return t.UTC().Format(time.RFC3339)
}

// The task must still belong to the current entry; a later entry can supersede it.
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
	if !counted || now.Sub(laterStallTime(since, floor.at)) <= workflow.StrandedReleaseWake {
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

// A queued start within the bound can still recover the same failed or retired session.
func architectClaimUnreachable(root record.Issue, row record.PhaseEntry, run record.RoleRun, sent bool, floor stallFloor, now time.Time) (bool, workflow.ArchitectRelaunch) {
	if !record.InWorkflow(root) {
		return false, workflow.RelaunchNone
	}
	held := run.Claim
	if held != nil && held.State != supervise.StateFailed && held.State != supervise.StateRetired {
		return false, workflow.RelaunchNone
	}
	relaunch := workflow.ArchitectRelaunchOf(run, root, floor.at, now)
	if relaunch == workflow.RelaunchNext {
		return false, relaunch
	}
	if held != nil {
		return !sent, relaunch
	}
	return row.Entry != 0 && !row.RaisedAt.IsZero() &&
		now.Sub(laterStallTime(row.RaisedAt, floor.at)) > workflow.StrandedReleaseWake, relaunch
}

// Admission may predate a resumed entry; pause pacing can also hold the architect's launch.
func architectSlowBeforeGate(root record.Issue, gate record.TreeGate, admittedAt time.Time, row record.PhaseEntry, run record.RoleRun,
	floor stallFloor, letOut, now time.Time,
) bool {
	if root.Phase != phase.Admitted || len(gate.Rows) > 0 {
		return false
	}
	since := laterStallTime(admittedAt, row.RaisedAt)
	if since.IsZero() {
		return false
	}
	from := laterStallTime(laterStallTime(since, floor.at), letOut)
	if held := run.Claim; held != nil && row.Entry != 0 && held.Handshake.Entry == row.Entry &&
		held.Handshake.Generation == root.TreeRun() {
		from = laterStallTime(from, held.Handshake.ConfirmedAt)
	}
	return now.Sub(from) > workflow.ArchitectGateWake
}

func laterStallTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
