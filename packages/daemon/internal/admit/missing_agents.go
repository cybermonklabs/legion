package admit

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type phaseWorker struct {
	issue         record.Issue
	root          record.Issue
	role          claim.Role
	token         claim.Token
	run           record.Run
	step          record.RunningStep
	deliveryPhase phase.Phase
}

func phaseWorkerRoot(issue record.Issue, byKey map[string]record.Issue, facts record.LineFacts) (record.Issue, bool) {
	if len(workflow.OpenStepsOf(issue)) == 0 || !record.AtWork(issue, facts.Gates[issue.Tree]) {
		return record.Issue{}, false
	}
	root, rooted := byKey[issue.Tree]
	if !rooted || root.Lingers() {
		return record.Issue{}, false
	}
	return root, true
}

func (a *Admission) phaseWorkersOf(project string, issue, root record.Issue, runs []record.Run) []phaseWorker {
	var workers []phaseWorker
	for _, step := range workflow.OpenStepsOf(issue) {
		run, found := record.RunOfStep(runs, issue.Key, step)
		if !found {
			continue
		}
		token, ours := run.ClaimOf(project)
		if !ours || slices.ContainsFunc(workers, func(worker phaseWorker) bool { return worker.token == token }) {
			continue
		}
		deliveryPhase := step.Phase
		step.Role = run.Role
		if at, ok := run.Phase(); ok {
			step.Phase = at
		}
		workers = append(workers, phaseWorker{issue: issue, root: root, role: run.Role, token: token, run: run, step: step, deliveryPhase: deliveryPhase})
	}
	return workers
}

func (a *Admission) rootArchitectOf(project string, issue record.Issue) (phaseWorker, bool) {
	if !claim.IsTreeRoot(issue.Key, issue.Tree) || issue.Lingers() {
		return phaseWorker{}, false
	}
	token, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
	if err != nil {
		return phaseWorker{}, false
	}
	return phaseWorker{issue: issue, root: issue, role: claim.RoleArchitect, token: token}, true
}

type owedEntryRole struct {
	Issue  record.Issue
	Role   claim.Role
	Entry  int64
	Run    record.Run
	Row    record.PhaseRow
	Step   record.RunningStep
	Send   entrySend
	Given  int64
	Repair workflowcore.StepEntryRepair
}

type entrySend int

const (
	sendPhaseEntry entrySend = iota
	resendOpenStepEntry
	resendArchitectStart
	raiseArchitectEntry
)

func agentMissing(c *record.RoleClaim) bool {
	return c == nil || c.State == supervise.StateQueued
}

func (a *Admission) owedEntryRoles(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot,
	facts record.LineFacts,
) ([]owedEntryRole, error) {
	read, err := a.readSlotHolders(ctx, tx, issues, slots, facts, "")
	if err != nil {
		return nil, err
	}
	return a.owedOf(ctx, tx, read)
}

type slotHolder struct {
	phaseWorker
	admittedAt time.Time
}

type slotReading struct {
	holders    []slotHolder
	runs       map[claim.Token]record.RoleRun
	architects map[string]record.PhaseEntry
}

func (a *Admission) readSlotHolders(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot,
	facts record.LineFacts, architectOf string,
) (slotReading, error) {
	byKey := make(map[string]record.Issue, len(issues))
	for _, issue := range issues {
		byKey[issue.Key] = issue
	}
	project, err := claim.ProjectToken(a.project)
	if err != nil {
		return slotReading{}, err
	}
	var read slotReading
	type candidate struct {
		issue         record.Issue
		admittedAt    time.Time
		architectOnly bool
	}
	var candidates []candidate
	seen := make(map[string]struct{}, len(slots))
	take := func(issue record.Issue, admittedAt time.Time) {
		if _, already := seen[issue.Key]; already {
			return
		}
		seen[issue.Key] = struct{}{}
		candidates = append(candidates, candidate{issue: issue, admittedAt: admittedAt})
	}
	for _, slot := range slots {
		if issue, recorded := byKey[slot.Issue]; recorded {
			take(issue, slot.AdmittedAt)
		}
	}
	for _, issue := range issues {
		if !facts.InSlotlessPhase(issue) || !record.InWorkflow(issue) {
			continue
		}
		root, rooted := byKey[issue.Tree]
		if !rooted || !record.TreeRuns(root, facts.Lifecycles[root.Key], facts.Gates[root.Key]) {
			continue
		}
		take(issue, time.Time{})
	}
	for _, issue := range issues {
		if issue.ReleasedForWaitAt == nil || !record.InWorkflow(issue) {
			continue
		}
		if _, already := seen[issue.Key]; already {
			continue
		}
		if _, selected := a.rootArchitectOf(project, issue); !selected || !record.TreeRuns(issue, facts.Lifecycles[issue.Key], facts.Gates[issue.Key]) {
			continue
		}
		seen[issue.Key] = struct{}{}
		candidates = append(candidates, candidate{issue: issue, architectOnly: true})
	}
	if architectOf != "" {
		candidates = slices.DeleteFunc(candidates, func(c candidate) bool { return c.issue.Key != architectOf })
	}
	weighed := make([]string, 0, len(candidates))
	for _, c := range candidates {
		weighed = append(weighed, c.issue.Key)
	}
	if read.architects, err = a.store.ArchitectEntries(ctx, tx, weighed); err != nil {
		return slotReading{}, fmt.Errorf("read the architect entries of %d slot holders: %w", len(weighed), err)
	}
	var open []record.Run
	if architectOf == "" {
		if open, err = a.store.OpenRuns(ctx, tx, weighed); err != nil {
			return slotReading{}, fmt.Errorf("read the open runs of %d slot holders: %w", len(weighed), err)
		}
	}
	var keys []record.RoleRunKey
	hold := func(held phaseWorker, admittedAt time.Time) {
		read.holders = append(read.holders, slotHolder{phaseWorker: held, admittedAt: admittedAt})
		keys = append(keys, record.RunKey(held.token, held.issue, held.role))
	}
	for _, c := range candidates {
		if !c.architectOnly && architectOf == "" {
			if root, ok := phaseWorkerRoot(c.issue, byKey, facts); ok &&
				record.TreeRuns(root, facts.Lifecycles[root.Key], facts.Gates[root.Key]) {
				for _, worker := range a.phaseWorkersOf(project, c.issue, root, open) {
					hold(worker, c.admittedAt)
				}
			}
		}
		if architect, selected := a.rootArchitectOf(project, c.issue); selected {
			hold(architect, c.admittedAt)
		}
	}
	if len(keys) == 0 {
		return read, nil
	}
	if read.runs, err = a.store.RoleRuns(ctx, tx, keys); err != nil {
		return slotReading{}, err
	}
	return read, nil
}

func (a *Admission) owedOf(ctx context.Context, tx pgx.Tx, read slotReading) ([]owedEntryRole, error) {
	var candidates []workflowcore.StepEntryCandidate
	for i := range read.holders {
		held := &read.holders[i].phaseWorker
		claimRun := read.runs[held.token]
		if held.role == claim.RoleArchitect || !agentMissing(claimRun.Claim) || !held.currentEntry(claimRun.Claim) {
			continue
		}
		checkLoss := workflow.OwedEntry(claimRun, held.root, held.role, held.run.Entry.Entry)
		candidates = append(candidates, workflowcore.StepEntryCandidate{Run: &held.run, CheckLoss: checkLoss})
	}
	repairs, err := workflowcore.StepEntryRepairs(ctx, tx, a.store, a.project, candidates)
	if err != nil {
		return nil, err
	}
	var owed []owedEntryRole
	for i := range read.holders {
		held := &read.holders[i]
		run := read.runs[held.token]
		if !agentMissing(run.Claim) {
			continue
		}
		entry := record.PhaseEntry{Entry: held.run.Entry.Entry, RaisedAt: held.run.StartedAt}
		current := held.step.Phase
		send := sendPhaseEntry
		repair := repairs[held.run.Ref]
		if held.role == claim.RoleArchitect {
			entry, current = read.architects[held.issue.Key], held.issue.Phase
			send = resendArchitectStart
			if entry.Entry == 0 && run.Claim != nil {
				send = raiseArchitectEntry
			}
		} else {
			if !held.currentEntry(run.Claim) || repair.NoLegacySend {
				continue
			}
			if repair.Ref.Episode != 0 {
				if held.entryCovered(run) {
					continue
				}
				send = resendOpenStepEntry
			}
		}
		if send != resendOpenStepEntry && send != raiseArchitectEntry && !workflow.OwedEntry(run, held.root, held.role, entry.Entry) {
			continue
		}
		if c := run.Claim; send != resendOpenStepEntry && c != nil && c.Pending != nil &&
			c.Pending.StillWorked(held.issue.GenerationOf("start", held.role), current, c.State) {
			continue
		}
		if held.role == claim.RoleArchitect {
			reached, err := a.architectReached(ctx, tx, held.issue, entry, run)
			if err != nil {
				return nil, err
			}
			if !reached {
				continue
			}
		}
		role := owedEntryRole{Issue: held.issue, Role: held.role, Entry: entry.Entry, Run: held.run, Step: held.step,
			Send: send, Given: workflow.GivenEntry(run, held.role), Repair: repair}
		if held.role == claim.RoleArchitect {
			rows, err := a.store.Phases(ctx, tx, held.issue.Key)
			if err != nil {
				return nil, fmt.Errorf("read the phase rows of %s: %w", held.issue.Key, err)
			}
			role.Row = record.ArchitectRow(rows)
		}
		owed = append(owed, role)
	}
	return owed, nil
}

func (held *phaseWorker) currentEntry(c *record.RoleClaim) bool {
	r := held.run
	if r.Mark != record.RunOpen || r.Ref.Generation() != held.issue.Generation || r.Entry.Entry <= 0 ||
		r.Kept.Report != nil && *r.Kept.Report != "" ||
		!record.InWorkflow(held.issue) || !record.InWorkflow(held.root) || !held.root.HandedOver {
		return false
	}
	return r.Wait == nil || r.Wait.EndedAt != nil || c == nil || r.Wait.Session != c.Session
}

func (held *phaseWorker) entryCovered(run record.RoleRun) bool {
	entry := held.run.Entry.Entry
	given := workflow.GivenEntry(run, held.role)
	c := run.Claim
	if given > entry || c != nil && c.Tree == held.root.Key && given == entry &&
		!supervise.IsGone(c.State) && c.State != supervise.StateQueued {
		return true
	}
	task, branch := held.run.Ref.Task().String(), held.run.Branch
	matchesWork := func(gotTask, gotBranch string) bool {
		return (gotTask == task || gotTask == "" && task == "default") &&
			cmp.Or(gotBranch, claim.IssueBranch(held.issue.Key)) == branch
	}
	generation := held.issue.GenerationOf("start", held.role)
	if c != nil && c.Pending != nil && c.PendingHasText && c.Tree == held.root.Key {
		p := c.Pending
		if p.StillWorked(generation, held.deliveryPhase, c.State) && cmp.Or(p.Role, c.Role) == held.role &&
			(p.Entry == entry || p.PhaseAssignment && p.PhaseAssignmentEntry == entry) && matchesWork(p.PlanTask, p.Branch) {
			return true
		}
	}
	stop := workflow.ActingStop(run, held.root)
	for _, queued := range run.Queued {
		q := queued.Request
		if workflow.StartActs(queued, stop, held.deliveryPhase) && q.Role == held.role && q.Tree == held.root.Key &&
			q.Generation == generation && q.Entry == entry && q.Task != "" && matchesWork(q.PlanTask, q.Branch) && (queued.Running ||
			(given < entry || q.ResendEntry) && (c == nil || c.State != supervise.StateFailed || !q.RuleResume)) {
			return true
		}
	}
	return false
}

func (a *Admission) architectReached(ctx context.Context, tx pgx.Tx, root record.Issue, entry record.PhaseEntry,
	run record.RoleRun,
) (bool, error) {
	if _, pending := workflow.ArchitectStartPending(root, entry.Entry, run); pending {
		return false, nil
	}
	return a.architectServed(ctx, tx, root, entry, run)
}

func (a *Admission) architectServed(ctx context.Context, tx pgx.Tx, root record.Issue, entry record.PhaseEntry,
	run record.RoleRun,
) (bool, error) {
	if !workflow.ArchitectHearsSlotted(root) {
		return false, nil
	}
	reached, err := workflow.ArchitectAtWork(ctx, tx, a.store, root, entry, run)
	if err != nil {
		return false, fmt.Errorf("read whether the architect of %s is the role at work there: %w", root.Key, err)
	}
	return reached, nil
}

func (a *Admission) startMissingAgents(ctx context.Context, tx pgx.Tx, issues []record.Issue, slots []record.Slot,
	facts record.LineFacts,
) error {
	owed, err := a.owedEntryRoles(ctx, tx, issues, slots, facts)
	if err != nil {
		return err
	}
	for _, role := range owed {
		current := role.Step.Phase
		if role.Role == claim.RoleArchitect {
			current = role.Issue.Phase
		}
		behind := func() {
			a.log.Warn("admission: a role was behind the entry it stands on, so that entry's work is sent again",
				"issue", role.Issue.Key, "role", role.Role, "phase", current, "entry", role.Entry, "given", role.Given)
		}
		switch role.Send {
		case raiseArchitectEntry:
			if err := a.engine.StartArchitect(ctx, tx, role.Issue); err != nil {
				return fmt.Errorf("raise the phase entry of the architect of slotted root %s: %w", role.Issue.Key, err)
			}
			pg.OnCommit(ctx, func() {
				a.log.Warn("admission: a root architect's phases row named no entry, so the pass raised one and sent its work",
					"issue", role.Issue.Key, "role", role.Role, "phase", role.Issue.Phase, "given", role.Given)
			})
		case resendArchitectStart:
			if err := a.engine.SendArchitectStart(ctx, tx, role.Issue, role.Row); err != nil {
				return fmt.Errorf("start the architect of slotted root %s again: %w", role.Issue.Key, err)
			}
			pg.OnCommit(ctx, behind)
		case resendOpenStepEntry:
			repair := role.Repair
			if err := a.engine.SendOwedEntryOfStep(ctx, tx, role.Issue, role.Step, role.Run, repair.Ref,
				role.Run.Ref.Generation(), repair.Fresh, repair.Reason); err != nil {
				return fmt.Errorf("resend the worker entry of slotted issue %s: %w", role.Issue.Key, err)
			}
			pg.OnCommit(ctx, func() {
				a.log.Warn("admission: sent the work of an open step obligation again", "issue", role.Issue.Key,
					"role", role.Role, "entry", role.Entry, "obligation", repair.Ref.Subject, "episode", repair.Ref.Episode)
			})
		case sendPhaseEntry:
			scope, err := a.engine.ScopeOfStep(ctx, tx, role.Issue, role.Step)
			if err != nil {
				return err
			}
			if err := a.engine.SendOwedEntry(ctx, tx, scope, role.Role, role.Run); err != nil {
				return fmt.Errorf("start the worker of slotted issue %s again: %w", role.Issue.Key, err)
			}
			pg.OnCommit(ctx, behind)
		}
	}
	return nil
}
