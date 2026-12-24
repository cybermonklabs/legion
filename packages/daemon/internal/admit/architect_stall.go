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
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type architectStall struct {
	root         record.Issue
	arm          record.ArchitectStallArm
	why          string
	at           time.Time
	token        claim.Token
	entry        record.PhaseEntry
	run          record.RoleRun
	admittedAt   time.Time
	slotIndex    int
	pause        stallFloor
	recheck      bool
	startQueued  bool
	startPending bool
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
			arm record.ArchitectStallArm
			why string
		}{
			{record.ArchitectTookNothing, took},
			{record.ArchitectClaimUnreachable, unreachable},
			{record.ArchitectSlowBeforeGate, architectSlowBeforeGate(root, facts.Gates[root.Tree], held.admittedAt, row, run, floor,
				letOuts[root.Key], now)},
		} {
			if arm.why != "" {
				stalls = append(stalls, architectStall{
					root: root, arm: arm.arm, why: arm.why, at: now, token: held.token, entry: row, run: run,
					admittedAt: held.admittedAt, slotIndex: held.slotIndex, pause: floor, startQueued: sent[root.Key],
					startPending: sent[root.Key] || relaunch != workflow.RelaunchNone,
					recheck:      arm.arm == record.ArchitectClaimUnreachable && relaunch == workflow.RelaunchNone && canRecheckArchitect(root, run, facts),
				})
			}
		}
	}
	return stalls, nil
}

type stallFloor struct {
	pause int64
	at    time.Time
}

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

func (f stallFloor) count(since time.Time) (from time.Time, said string) {
	if !f.at.After(since) {
		return since, ""
	}
	return f.at, fmt.Sprintf(" That time is counted from the end of pause %d at %s, which held the project.",
		f.pause, f.at.UTC().Format(time.RFC3339))
}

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

const architectStallReportSource = "architect-stall-action"

func (s *architectStall) reportKey() string {
	switch s.arm {
	case record.ArchitectSlowBeforeGate:
		return fmt.Sprintf("%s:%s:%d:%d", s.token, s.arm, s.entry.Entry, s.admittedAt.UnixNano())
	case record.ArchitectTookNothing:
		return fmt.Sprintf("%s:%s:%d:%d", s.token, s.arm, s.run.Claim.Launch, s.entry.Entry)
	default:
		if c := s.run.Claim; c != nil {
			return fmt.Sprintf("%s:%s:launch:%d", s.token, s.arm, c.Launch)
		}
		return fmt.Sprintf("%s:%s:entry:%d", s.token, s.arm, s.entry.Entry)
	}
}

func stallReportKeys(stalls []architectStall) []string {
	keys := make([]string, len(stalls))
	for i := range stalls {
		if !stalls[i].recheck {
			keys[i] = stalls[i].reportKey()
		}
	}
	return keys
}

func canRecheckArchitect(root record.Issue, run record.RoleRun, facts record.LineFacts) bool {
	c := run.Claim
	if c == nil || c.State != supervise.StateFailed || c.SuspendedBy.Holds() || c.Tree != root.Tree ||
		!root.AllowsArchitectRecovery() ||
		!record.TreeRuns(root, facts.Lifecycles[root.Key], facts.Gates[root.Key]) {
		return false
	}
	return true
}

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
	if root.AwaitingPerson() {
		return run.Claim.Tree == root.Tree && !run.Claim.SuspendedBy.Holds() &&
			root.Hold == nil && !root.Lingers() && lifecycles[root.Key].OpenUnderWorkflow(), nil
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
		if root.ReleasedForWaitAt != nil || record.MainRule.InSlotlessPhase(root) {
			return true, nil
		}
		var slotted bool
		err := tx.QueryRow(ctx, `select exists (select 1 from slots where issue = $1)`, root.Key).Scan(&slotted)
		return slotted, err
	default:
		return false, nil
	}
}

func (a *Admission) recoverStalledArchitects(ctx context.Context, tx pgx.Tx, stalls []architectStall) error {
	if len(stalls) == 0 {
		return nil
	}
	keys := stallReportKeys(stalls)
	reported, err := record.ArchitectStallReports(ctx, tx, architectStallReportSource, keys)
	if err != nil {
		return err
	}
	for i := range stalls {
		stall := &stalls[i]
		if stall.recheck {
			if err := a.enqueue(ctx, tx, stall.root.Key, record.SuperviseRequest{
				Op: "start", Tree: stall.root.Tree, Role: claim.RoleArchitect,
				Generation: stall.root.GenerationOf("start", claim.RoleArchitect), RecheckFailedLaunch: &stall.run.Claim.Launch,
			}, stall.at); err != nil {
				return err
			}
			continue
		}
		if reported[keys[i]] {
			continue
		}
		fresh, err := a.store.MarkProcessed(ctx, tx, architectStallReportSource, keys[i])
		if err != nil {
			return err
		}
		if !fresh {
			continue
		}
		if err := a.actOnArchitectStall(ctx, tx, stall); err != nil {
			return err
		}
	}
	return nil
}

func (a *Admission) actOnArchitectStall(ctx context.Context, tx pgx.Tx, stall *architectStall) error {
	if stall.arm == record.ArchitectSlowBeforeGate {
		reason := fmt.Sprintf("The root entered slot %d at %s. It has no registered design gate. "+
			"Check the gate through the existing phase entry. %s %s", stall.slotIndex, stallTime(stall.admittedAt), stall.why, stall.evidence())
		return a.enqueue(ctx, tx, stall.root.Key, record.Notice{
			Kind: record.ArchitectStalledNotice, Role: claim.RoleArchitect, Phase: stall.root.Phase, Reason: reason,
		}, stall.at)
	}
	kind := "architect-took-nothing"
	var evidence string
	var launch uint64
	if stall.arm == record.ArchitectClaimUnreachable {
		kind = "architect-unreachable"
		evidence = "The root architect is unreachable. " + stall.evidence()
		if c := stall.run.Claim; c != nil {
			launch = c.Launch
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
				evidence += fmt.Sprintf(" Failure cause: %q.", *cause)
			}
			if failure != nil && *failure != "" {
				evidence += fmt.Sprintf(" Claim failure: %q.", storetext.FarSideError(*failure))
			}
			if startError != nil && *startError != "" {
				evidence += fmt.Sprintf(" Start row %d reported %q.", startRow, storetext.FarSideError(*startError))
			}
		}
	} else {
		evidence = "The architect has not confirmed the pending task. Do not send a second task. " + stall.evidence()
		launch = stall.run.Claim.Launch
		at, request, sendError, err := record.ArchitectStallReceipt(ctx, tx, stall.token, stall.run.Claim.Pending.ID)
		if err != nil {
			return err
		}
		if at != nil {
			evidence += fmt.Sprintf(" Delivery receipt: %s.", stallTime(*at))
			if request != nil && *request != "" {
				evidence += fmt.Sprintf(" Send request: %q.", *request)
			}
		}
		if sendError != nil && *sendError != "" {
			evidence += fmt.Sprintf(" Last send error: %q.", storetext.FarSideError(*sendError))
		}
	}
	if stall.startPending {
		evidence += " A start is still queued."
	}
	pg.OnCommit(ctx, func() {
		a.log.Error("admission: a root architect is still stalled",
			"issue", stall.root.Key, "arm", kind, "claim", stall.token, "launch", launch,
			"startPending", stall.startPending, "reason", stall.why, "evidence", evidence)
	})
	return nil
}

func (s *architectStall) evidence() string {
	text := fmt.Sprintf("Root %s, Dispatch sequence %d. Architect phase entry %d, raised at %s.",
		s.root.Key, s.root.LastDispatchSeq, s.entry.Entry, stallTime(s.entry.RaisedAt))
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
	if now.Sub(from) <= workflow.StrandedReleaseWake {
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

func firstQueued(held record.RoleClaim) time.Time {
	task, handshake := held.Pending, held.Handshake
	if handshake.Entry == task.Entry && handshake.Generation == task.Generation && !handshake.QueuedAt.IsZero() {
		return handshake.QueuedAt
	}
	return task.QueuedAt
}

func architectClaimUnreachable(root record.Issue, row record.PhaseEntry, run record.RoleRun, sent bool, floor stallFloor, now time.Time) (string, workflow.ArchitectRelaunch) {
	if !record.InWorkflow(root) {
		return "", workflow.RelaunchNone
	}
	held := run.Claim
	if held != nil && held.State != supervise.StateFailed && held.State != supervise.StateRetired {
		return "", workflow.RelaunchNone
	}
	relaunch := workflow.ArchitectRelaunchOf(run, root, floor.at, now)
	if relaunch == workflow.RelaunchNext {
		return "", relaunch
	}
	var waits string
	if root.AwaitingPerson() {
		waits = " The root waits on a person, and the daemon queues the next start of its architect when that wait is answered."
	}
	if held != nil {
		if sent {
			return "", relaunch
		}
		if relaunch == workflow.RelaunchFailing {
			return fmt.Sprintf("the architect claim of %s is %s. The start of its run has run against it and left it %s, and the outbox only runs that start again on its backoff. The root stands at %s in the workflow.%s",
				root.Key, held.State, held.State, root.Phase, waits), relaunch
		}
		return fmt.Sprintf("the architect claim of %s is %s, no start of its run queued in the last %s waits to relaunch it, and the root stands at %s in the workflow.%s",
			root.Key, held.State, workflow.StrandedReleaseWake, root.Phase, waits), relaunch
	}
	if row.Entry == 0 || row.RaisedAt.IsZero() {
		return "", relaunch
	}
	from, floored := floor.count(row.RaisedAt)
	if now.Sub(from) <= workflow.StrandedReleaseWake {
		return "", relaunch
	}
	queue := "no start of one queued in the last " + workflow.StrandedReleaseWake.String() + " waits to create it"
	if sent {
		queue = "the daemon wrote the start of its architect again in the same transaction as this report"
	}
	return fmt.Sprintf("%s holds no architect claim at all, and %s. The work of phase entry %d has stood since %s.%s%s",
		root.Key, queue, row.Entry, row.RaisedAt.UTC().Format(time.RFC3339), floored, waits), relaunch
}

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
		from, counted = letOut, fmt.Sprintf(" That time is counted from %s, when the daemon let out its architect's launch, which pause %d held.",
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
