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

func (s architectStall) mark() record.ArchitectStall {
	return record.ArchitectStall{Issue: s.root.Key, Tree: s.root.Tree, Generation: s.root.TreeRun(), Arm: s.arm, At: s.at}
}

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

func (a *Admission) failedArchitects(ctx context.Context, tx pgx.Tx, read slotReading) ([]record.Issue, error) {
	var failed []record.Issue
	for i := range read.holders {
		held := &read.holders[i]
		if held.role != claim.RoleArchitect {
			continue
		}
		run := read.runs[held.token]
		if run.Claim == nil || run.Claim.State != supervise.StateFailed || !record.InWorkflow(held.issue) ||
			slices.ContainsFunc(run.Queued, func(row record.QueuedSupervise) bool { return workflow.StartsWork(row.Request) }) {
			continue
		}
		waiting, err := workflow.RootWaitsOnDeclaredAsk(ctx, a.store, tx, held.issue)
		if err != nil {
			return nil, err
		}
		if !waiting {
			failed = append(failed, held.issue)
		}
	}
	return failed, nil
}

func (a *Admission) retryFailedArchitects(ctx context.Context, tx pgx.Tx, read slotReading, sent []owedEntryRole) error {
	failed, err := a.failedArchitects(ctx, tx, read)
	if err != nil {
		return err
	}
retry:
	for _, root := range failed {
		for i := range sent {
			if role := &sent[i]; role.Role == claim.RoleArchitect && role.Issue.Key == root.Key {
				continue retry
			}
		}
		if err := a.enqueue(ctx, tx, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
			Generation: root.GenerationOf("start", claim.RoleArchitect)}, a.now()); err != nil {
			return err
		}
	}
	return nil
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

func (f stallFloor) count(since time.Time) time.Time {
	if f.at.After(since) {
		return f.at
	}
	return since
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
	return a.architectStalls(ctx, tx, read, facts, floor, true)
}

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
