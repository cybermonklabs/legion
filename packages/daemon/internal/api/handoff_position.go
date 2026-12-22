package api

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// completionPosition is where issue key stands as the completion route reads it, in one repeatable-read
// snapshot: the issue record, its tree's generation (the root's) and whether the tree lingers, the
// task of its plan whose step completes (completingTask; "" for an issue with no plan rows at its
// generation, which walks today's line), its pass — that task's count of returns to an earlier
// step, which an issue with no plan rows keeps on its implementer's phases row
// (record.ImplementerCounts), which tells each implementing, testing, and reviewing pass from the
// last — the place the task stands at (record.PlanTask.Place) and the task's steps, the issue's
// phases rows, its pull request record, nil while none is recorded — the completion route judges
// the head a completion names against it, and the owed route reads it in merging, where a merged
// pull request is what finishes the phase (record.MergedInMerging), and for the merge forward that
// holds the asking role (record.MergeForwardHolds) — the issue's open runs where that merge forward
// is owed, which name the worker it holds (record.MergeForwardWorker), the issue's entry runs, whose
// starts raised the entry each role stands on (record.Store.EntryRuns), the production check at the
// requested opening, nil if no opening is requested or none is recorded there, and, where an
// opening is requested or the issue is done, the newest open check, which only a refusal's text
// reads (checkReport, doneNotServed). The snapshot also holds the retro the claim serves, open or
// ended, and its key (readCompletionRetro). Each route reads a role's row where the task stands
// (roleRow) and that role's entry run (roleEntry). The owed route holds the asking claim to
// stepClaim as the completion route holds a completion to it (workflow's HANDOFF_NOT_THE_STEPS_WORKER).
// stepClaim is the claim working the role's plan step (stepWorker), "" for a row that runs no step.
//
// Of a plan of any count of tasks, one among them, the position is the completing task's: task is
// its id, the pass is that task's, its place, its steps and whether it merges are that task's, the
// pull request is the row on the completing run's branch, or its task's before a run starts,
// which for the one task of a plan of one is the issue's merge pull request, and branch its branch
// (record.PlanTask.BranchOf), and taskState its state. phase and hold are where the completing
// task stands alone (record.StandingOfTask), whatever the plan's count of tasks; of an issue with
// no plan rows, and of a completion of no task of the plan (noStep), the issue's own phase and hold
// as its record holds them, as before tasks. issue is the issue's own record whatever its plan,
// which carries no task's standing: a refusal about the issue reads it (the done issue's,
// CHECK_LOOK_NOT_SERVED), and every reading of where the completion stands reads phase and hold.
// noStep says the completion is of no task of the plan, and of no phase of it. Of an issue with no
// plan rows, task and taskState are "", branch the issue's own and the pull request the issue's
// own row, as before tasks.
//
// completion is the phase of the run the claim completing runs, or last ran, at the issue's
// generation (record.Run.Phase), and ran whether that claim runs or ran one there at all: the
// phase a completion is of (selectCompletion). run is that run, the zero run where the claim runs
// none, and taskID the stored identity of the completing task, "" of an issue with no plan rows:
// the pull request is read by them (handoffPosition). workerRole is the role of that run, "" where
// the claim runs none (stepRole), and plan the issue's stored plan at its generation, nil where it
// has none.
// base is the required non-default branch of the task's pull request (StoredPlan.BaseOf).
// Tasks with no joined inputs retain their existing stacked-branch behavior.
// refused is each start of a plan's task the engine refused that the core still owes
// (workflowcore.RefusedStarts), read for the owed route alone: rule 7a reads them (stands).
type completionPosition struct {
	issue           *record.Issue
	phase           phase.Phase
	hold            *record.Hold
	completion      phase.Phase
	ran             bool
	run             record.Run
	taskID          record.TaskID
	taskState       record.TaskState
	treeGeneration  uint64
	lingers         bool
	task            string
	noStep          bool
	branch          string
	base            string
	workerRole      claim.Role
	pass            int
	at              record.TaskPlace
	steps           []record.PlanStep
	merges          bool
	rows            []record.PhaseRow
	pullRequest     *record.PullRequest
	runs            []record.Run
	entries         []record.Run
	check           *record.ProductionCheck
	newestOpenCheck *record.ProductionCheck
	stepClaim       claim.Token
	retroKey        record.TaskRetroKey
	retro           *record.RunRetro
	openRetros      []record.RunRetro
	plan            *record.StoredPlan
	refused         []workflowcore.RefusedStart
}

// roleRow is the report row where role's task stands. Entries and workers come from runs.
func (p completionPosition) roleRow(role claim.Role) record.PhaseRow {
	return record.PhaseRowAt(p.rows, role, p.task, p.at, p.steps, p.merges, p.standsAt())
}

// standsAt is the phase the completing task stands at as the rules of a role's row and run read it
// (record.StandsAtOf over phase and hold).
func (p completionPosition) standsAt() phase.Phase {
	return record.StandsAtOf(p.phase, p.hold)
}

// stepRole is the immutable role of the completing claim's stored run. A claim that has not
// worked a run retains its own role, as the architect does at sign-off.
func (p completionPosition) stepRole(role claim.Role) claim.Role {
	if p.workerRole != "" {
		return p.workerRole
	}
	return role
}

// runPlace is the place of role's run where the task stands (record.RunPlaceAt, by the rule of
// roleRow), and whether the task gives role one.
func (p completionPosition) runPlace(role claim.Role) (record.StepPlace, bool) {
	return record.RunPlaceAt(role, p.task, p.at, p.steps, p.merges, p.standsAt())
}

// stands is the workflow core's reading of the completing claim's completion of its step
// (coreworkflow.StepStands), so the owed route tells a claim it owes its step only where the core
// takes that completion. role is the run's role (stepRole), and the place the task's line gives it
// is runPlace's.
//
// Rule 7a: superseding is the highest entry of a start the engine refused and the core still owes
// at that place and role (refused, workflowcore.RefusedStarts), against entry, the entry role stands
// on there (roleEntry). It is read at every place of a plan's task, the starts the core's own read
// of refused starts holds.
//
// Rule 9a: the claim's run is its task's own current run at the step the task stands at, where the
// issue's running steps hold one of the task, the role and that place (a step that waits for its
// join, its agent or its attestation is none, record.RunningOf). It is read for a run of the phase
// the task stands in, of a plan's task standing at a step, the one position where rule 9a can
// refuse a completion the rules before it admit: a run of another phase is the left-phase rule's;
// the one task of an issue with no plan rows walks today's line, which gives each role one place
// but the implementer, whose two are of two phases, and that task never waits for its agent (the
// loader sets no wait off a plan, load.go's task); and at a retro or a merge the place's own role
// alone works there, a merge reserving no agent. p holds an issue.
func (p completionPosition) stands(role claim.Role, entry int64) bool {
	if p.run.AuxiliaryRead != nil {
		return p.run.Mark == record.RunOpen && p.run.Role == role && p.run.Entry.Entry == entry
	}
	place, ok := p.runPlace(role)
	at := place.TaskPlace()
	var superseding int64
	for _, r := range p.refused {
		if ok && r.Task == p.task && r.Place == at && r.Role == role {
			superseding = max(superseding, r.Entry)
		}
	}
	if p.task == "" || !p.ran || p.completion != p.phase || p.at.Kind != record.PlaceStep {
		return !coreworkflow.Superseded(superseding, entry)
	}
	runs := ok && slices.ContainsFunc(p.issue.Running, func(step record.RunningStep) bool {
		return step.Task == p.task && step.Role == role && step.At == at
	})
	run := p.run.Ref.Place()
	task := coreworkflow.Task{ID: p.task, At: int64(p.at.Position)}
	return coreworkflow.StepStands(coreworkflow.ReportPlace{Task: task, Place: int64(place.Place), RunsStep: runs,
		Own: p.run.Role == role, RunTask: run.Task, RunPlace: int64(run.Place)}, superseding, entry)
}

// roleEntry is the run whose start raised the entry role stands on where the task stands: the run
// of the place of role's row there (runPlace), among the issue's entry runs (record.EntryRunAt),
// and for an issue with no plan rows and a role the task gives no place the role's run of its
// highest entry. The routes read from it the phase entry the role's current phase is on
// (record.RunEntry.Entry, 0 for a role that stands on none) and whether the
// start that raised it moved the issue back (record.RunEntry.MovedBack). A phase worker's entry is
// its run's, as the workflow reads it (entryRunIn). The architect runs no step, and its entry is
// its own phases row's (record.ArchitectRow), as the workflow's raise writes it. p holds an issue.
func (p completionPosition) roleEntry(role claim.Role) record.Run {
	if role == claim.RoleArchitect {
		architect := record.ArchitectRow(p.rows)
		return record.Run{Role: role, Entry: record.RunEntry{Entry: architect.Entry, Task: architect.EntryTask}}
	}
	if p.run.AuxiliaryRead != nil && p.run.Role == role {
		return p.run
	}
	place, placed := p.runPlace(role)
	return record.EntryRunAt(p.entries, p.issue.Key, p.issue.Generation, role, place, placed)
}

// stepWorker is the claim of the agent that works role's step where the task stands, in project:
// the claim of the run whose start raised the entry role stands on there (roleEntry), where it is
// of the issue's generation and names a claim of project (record.Run.ClaimOf), as the workflow's
// fence reads it (entryWorker); and for a step no run of which has started at this generation,
// the claim its start will run it on (record.StepRunClaim), at role's own place there (runPlace).
// An earlier generation's entry supplies the number to raise, not the claim. So a step's worker is
// the same claim before its run starts and after. p holds an issue.
func (p completionPosition) stepWorker(project string, role claim.Role) (claim.Token, error) {
	return record.EntryWorker(project, p.issue.Key, p.issue.Generation, role, p.roleEntry(role), func() (record.PlanStep, bool) {
		if place, placed := p.runPlace(role); placed {
			return record.StepOfPlace(p.steps, place.TaskPlace())
		}
		return record.PlanStep{}, false
	})
}

// handoffPosition reads key's position (completionPosition) for the claim completing, the claim of
// role that completes or that asks what it owes, and, where one is named, the production check
// opened at checkOpenedAt; an issue the workflow does not record is a position with no issue and
// no error. The pull request is the completing run's row, else the task's, else the issue's merge
// row for a run with no plan rows: each route reads its head and state and writes nothing of it.
// Where claimSnapshot is non-nil and no check is named, the completion route reads its stored
// claim into claimSnapshot through the same transaction; the owed route supplies the claim it
// authenticated. Where no check is named, the position is of the run whose start raised the entry
// that claim serves (completionStanding). The completion route with no check named, and the owed
// route always, also read the retro that claim serves at the same moment (readCompletionRetro).
// Where owes, the position also holds the refused starts the owed route reads (refused).
func (s *server) handoffPosition(ctx context.Context, key string, role claim.Role, completing claim.Token, checkOpenedAt *time.Time,
	claimSnapshot *supervise.Claim, owes bool) (completionPosition, error) {
	var position completionPosition
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := s.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		root := issue
		if !claim.IsTreeRoot(issue.Key, issue.Tree) {
			if root, err = s.records.Issue(ctx, tx, issue.Tree); err != nil {
				return err
			}
			if root == nil {
				return fmt.Errorf("the tree root %s of %s is not recorded", issue.Tree, issue.Key)
			}
		}
		var served *supervise.Claim
		if claimSnapshot != nil && checkOpenedAt == nil {
			if !owes {
				if *claimSnapshot, err = store.ClaimTx(ctx, tx, completing); err != nil {
					return err
				}
			}
			served = claimSnapshot
		}
		pos, err := s.completionStanding(ctx, tx, issue, completing, served)
		if err != nil {
			return err
		}
		pos.treeGeneration, pos.lingers = root.TreeRun(), root.Lingers()
		if pos.entries, err = s.records.EntryRuns(ctx, tx, []string{key}); err != nil {
			return err
		}
		// The base of the completing task's pull request, where it is a need's branch or its join
		// branch rather than the issue's default branch: the base the task started on where a later
		// version moved the plan's answer (record.PlanTask.StartedBase), else the plan's
		// (record.StoredPlan.BaseOf). The implementer's completion is held to a pull request against
		// it (implementationPullRequest).
		if pos.plan != nil && !pos.noStep {
			base, err := pos.plan.BaseOf(*issue, pos.task)
			if err != nil {
				return err
			}
			if row, ok := pos.plan.TaskOf(pos.task); ok && row.StartedBase != "" {
				base = row.StartedBase
			}
			if base != issue.DefaultBranch {
				pos.base = base
			}
		}
		if !pos.noStep {
			switch {
			case pos.run.Ref.Kind() != "":
				pos.pullRequest, err = s.records.PullRequestRowOfRun(ctx, tx, pos.run.Ref)
			case pos.taskID.String() != "":
				pos.pullRequest, err = s.records.PullRequestRowOfTask(ctx, tx, pos.taskID)
			case pos.plan == nil:
				pos.pullRequest, err = s.records.MergePullRequestRow(ctx, tx, key, "")
			}
			if err != nil {
				return err
			}
			// A run that began before a correction moved the issue can name a pull request of the
			// repository the issue left, which is none of the issue's (record.LeftBehind): its close,
			// merge or reopen, which the workflow writes on its row alone, told nobody and moves
			// nothing, so every reader of the position - a completion, an owed read, a review -
			// judges the task as naming none.
			if pr := pos.pullRequest; pr != nil && record.LeftBehind(issue, pr, s.renames.Same) {
				pos.pullRequest = nil
			}
			if pr := pos.pullRequest; pr != nil {
				// The task's worker is needed to judge an ask made at its implementation step.
				if _, open := record.OpenMergeForward(*pr); open {
					if pos.runs, err = s.records.OpenRuns(ctx, tx, []string{key}); err != nil {
						return err
					}
				}
			}
		}
		// The starts the core still owes that the engine refused (a role or model the deployment
		// lost), which rule 7a reads: the owed route tells a claim whose run such a start supersedes
		// that it owes nothing (completionPosition.stands). RefusedStarts reads a plan's lines alone,
		// as the core's own read of refused starts does.
		if owes && !pos.noStep && pos.task != "" {
			if pos.refused, err = workflowcore.RefusedStarts(ctx, tx, s.records, *issue); err != nil {
				return err
			}
		}
		if checkOpenedAt != nil {
			if pos.check, err = s.records.ProductionCheckAt(ctx, tx, key, *checkOpenedAt); err != nil {
				return err
			}
		}
		if checkOpenedAt != nil || issue.Phase == phase.Done {
			if pos.newestOpenCheck, err = s.records.NewestOpenProductionCheck(ctx, tx, key); err != nil {
				return err
			}
		}
		role = pos.stepRole(role)
		if pos.run.AuxiliaryRead != nil || pos.roleRow(role).StepTask != "" {
			if pos.stepClaim, err = pos.stepWorker(s.project, role); err != nil {
				return err
			}
		}
		if claimSnapshot != nil && (owes || checkOpenedAt == nil) {
			if err := s.readCompletionRetro(ctx, tx, &pos, *claimSnapshot); err != nil {
				return err
			}
			// A refusal on a done issue can tell a worker who has a report to make. These
			// task rows never choose the retro a completion reports.
			if !owes && issue.Phase == phase.Done && (pos.retroKey.Generation == 0 || retroReportRecorded(pos.retro, completing)) {
				if pos.openRetros, err = s.records.OpenTaskRetrosOfIssue(ctx, tx, key); err != nil {
					return err
				}
			}
		}
		position = pos
		return nil
	})
	return position, err
}

// selectCompletion supplies the phase a completion is of and the key of any no-phase retro c
// serves. The phase is the phase of the stored run c runs or last ran at the issue's generation
// (completionPosition.completion, record.Run.Phase). An architect
// claim that runs no such run, the architect's at admitted among them, completes the phase its
// task stands in (completionPosition.phase): the one standing fallback. Any other claim that runs
// no run with a known phase, and a claim whose completion is of no task of the plan
// (completionPosition.noStep), gets "": no phase is guessed from its role, its task or the issue.
// The retro never overrides the phase. A retained retro marker can outlast a report, whereas its
// retained-entry fallback requires an open retro. These describe the call, not permission to
// complete. The completion route reads the stored claim of its grant, and the record the stored
// claim its caller names.
func selectCompletion(position completionPosition, c *supervise.Claim) (phase.Phase, record.TaskRetroKey) {
	var of phase.Phase
	switch {
	case position.noStep:
	case position.ran:
		of = position.completion
	case c.Role == claim.RoleArchitect:
		of = position.phase
	}
	return of, position.retroKey
}

// completionStanding is the position of a completion by the claim completing of issue, read
// through tx: issue's phases rows, the plan of its generation, the run completing runs, or last
// ran, at that generation (record.Store.RunOfClaim), and that run's role, the task of the plan
// that run is of (completingTask), where that task stands and the phase of that run
// (record.Run.Phase). Its caller reads issue through the same tx. The completion route
// (handoffPosition) and the claimed record (describeCompletion) each read them once, in their
// own snapshot, and select alike for the same stored state. It reads no tree root, entry run,
// pull request or check, and leaves the task's base to the completion route (handoffPosition).
//
// Where the caller supplies served, completing's claim, the run is the one whose start raised the
// entry that claim serves, where that run is of another task or step than the claim's open or
// latest run (runOfServedEntry): entry numbers count per issue and role, so the claim's open run
// can be another task's, of an entry whose task has not reached the claim, while the completion
// it sends is the work of the entry it serves.
func (s *server) completionStanding(ctx context.Context, tx pgx.Tx, issue *record.Issue, completing claim.Token, served *supervise.Claim) (completionPosition, error) {
	key := issue.Key
	rows, err := s.records.Phases(ctx, tx, key)
	if err != nil {
		return completionPosition{}, err
	}
	stored, err := s.records.Plan(ctx, tx, key, issue.Generation)
	if err != nil {
		return completionPosition{}, err
	}
	// The run the completing claim runs, or last ran, at the issue's generation: the task a
	// completion of a plan is of (completingTask) and the phase it completes.
	run, ran, err := s.records.RunOfClaim(ctx, tx, key, issue.Generation, completing)
	if err != nil {
		return completionPosition{}, err
	}
	pos := standingOfRun(issue, rows, stored, run, ran)
	// A claim that runs no run at the generation (ran false) raised no entry there either: the runs
	// RunOfEntry reads are runs of that claim at that generation, which RunOfClaim reads too.
	if served != nil && ran {
		entryRun, found, err := s.runOfServedEntry(ctx, tx, pos, *served, completing)
		if err != nil {
			return completionPosition{}, err
		}
		if found {
			pos = standingOfRun(issue, rows, stored, entryRun, true)
		}
	}
	return pos, nil
}

// standingOfRun is the position of a completion of run, which ran says the completing claim runs or
// ran, on issue, its phases rows and the plan of its generation (completionStanding): run's role,
// the task of the plan run is of (completingTask), where that task stands, its pass and the phase
// of run (record.Run.Phase).
func standingOfRun(issue *record.Issue, rows []record.PhaseRow, stored *record.StoredPlan, run record.Run, ran bool) completionPosition {
	pos := completionPosition{issue: issue, phase: issue.Phase, hold: issue.Hold, branch: claim.IssueBranch(issue.Key), rows: rows, run: run,
		workerRole: run.Role, plan: stored}
	counts := record.ImplementerCounts(rows)
	if stored != nil {
		if task, ok := completingTask(stored, run, ran); !ok {
			pos.noStep = true
		} else {
			pos.task, pos.taskID, pos.taskState, pos.branch, counts = task.Task, task.ID, task.State, task.BranchOf(issue.Key), task.Counts
			pos.at, pos.steps, pos.merges = task.Place, stored.Steps[task.Task], stored.MergesTask(task.Task)
			// A completion is keyed and judged where its task stands, whatever the plan's
			// count of tasks, by the rule the workflow reads its task's standing with
			// (workflow's TaskScope.standing, over record.StandingOfTask), on the line that
			// task walks, read from the plan as the workflow reads it (walkOfTask): a task
			// whose agent runs no step, a late report, a step that waits or a stopped task
			// among them, stands where its own place puts it. The merger's owed completion in
			// verifying reaches the workflow rather than being refused as a finished task's,
			// by the case of record.StandingOfTask that holds it.
			pos.phase, pos.hold = record.StandingOfTask(*issue, task, record.Line(stored.Steps[task.Task], pos.merges))
		}
	}
	pos.pass = counts.Pass
	if !pos.noStep {
		// The phase of the run the completing claim runs or last ran, read in this snapshot
		// beside where its task stands: the phase its completion is of (selectCompletion).
		pos.completion, pos.ran = run.Phase()
	}
	return pos
}

// runOfServedEntry is the run whose start raised the entry c serves at pos (claimServes, for the
// role of the run pos was read from, record.Store.RunOfEntry), where that run is of another task or
// step than pos's run; false where c serves no entry at the issue's generation, no run of token
// raised that entry, or that run is of pos's run's task and step.
func (s *server) runOfServedEntry(ctx context.Context, tx pgx.Tx, pos completionPosition, c supervise.Claim, token claim.Token) (record.Run, bool, error) {
	role := pos.stepRole(c.Role)
	serving, entry, _ := pos.claimServes(c, role, 0)
	if serving != pos.issue.Generation || entry <= 0 {
		return record.Run{}, false, nil
	}
	run, found, err := s.records.RunOfEntry(ctx, tx, pos.issue.Key, pos.issue.Generation, token, role, entry)
	if err != nil || !found || run.Ref.Place() == pos.run.Ref.Place() {
		return record.Run{}, false, err
	}
	return run, true, nil
}

// runStep is the step of the completing task whose run the position was read from, the step a
// completion reports (intake.HandoffComplete.Place); 0 where that run is no step of the task or the
// claim runs none.
func (p completionPosition) runStep() int {
	if run := p.run.Ref.Place(); run.Task == p.task && run.Kind == record.PlaceStep {
		return run.Place
	}
	return 0
}

// readCompletionRetro reads only the retro named by the claim or an unambiguous legacy entry.
// A marker can select the retro route even if the retro is gone; the route refuses it there.
func (s *server) readCompletionRetro(ctx context.Context, tx pgx.Tx, p *completionPosition, c supervise.Claim) error {
	issue := p.issue.Key
	ref := c.ServingRetroRef()
	if ref.Run != 0 {
		p.retroKey = record.TaskRetroKey{Issue: issue, Generation: uint64(ref.Run), Task: ref.Task}
		var err error
		if ref.Task != "" {
			p.retro, err = s.records.RetroOfTask(ctx, tx, p.retroKey)
		} else {
			p.retro, err = s.records.RetroOfAgent(ctx, tx, issue, uint64(ref.Run), c.Token)
			if p.retro != nil {
				p.retroKey = p.retro.Key()
			}
		}
		return err
	}

	// A retro phase that was still running at the close has no marker. Only the same
	// claim, generation and entry can report the retro the close kept for its turn.
	run, entry := servedRetroEntry(c, p.retroRole())
	if run == 0 || entry == 0 {
		return nil
	}
	retros, err := s.records.RetrosOfRun(ctx, tx, issue, run)
	if err != nil {
		return err
	}
	for i := range retros {
		row := &retros[i]
		if !row.AfterClose() || row.Agent != c.Token || row.Entry != entry {
			continue
		}
		if p.retro != nil {
			p.retro = nil
			return nil
		}
		p.retro = row
	}
	if p.retro != nil && p.retro.Open() {
		p.retroKey = p.retro.Key()
	}
	return nil
}

// retroRole is the role the claim serves a retro under: its run's recorded role where that run is
// the retro's (stepRole), which a start names after the task's last implementation step, so a
// custom implementation role's retro is served under that role; else the implementer.
func (p completionPosition) retroRole() claim.Role {
	if p.completion == phase.Retro {
		return p.stepRole(claim.RoleImplementer)
	}
	return claim.RoleImplementer
}

// servedRetroEntry reads the generation and entry together of the retro c serves under role. A
// confirmed phase or look replaces a retained retro turn; an unread delivery cannot lend its entry
// to the retired generation.
func servedRetroEntry(c supervise.Claim, role claim.Role) (uint64, int64) {
	deliveryRole, retired := role, c.RoleEntries[role].Served
	if supervise.OwnRole(c.Role, role) {
		deliveryRole, retired = "", c.ServedEntry
	}
	if p := c.Pending; p != nil {
		if !p.ConfirmedAt.IsZero() && (p.Phase != "" || p.CheckLook != (supervise.CheckLook{})) {
			if p.Phase != phase.Retro || p.Role != deliveryRole {
				return 0, 0
			}
			return p.Generation, p.Entry
		}
		if c.ServingGeneration == 0 && retired == 0 && p.Phase == phase.Retro &&
			p.Role == deliveryRole && c.ServingRun() == p.Generation && c.ServingEntry(role) == p.Entry {
			return p.Generation, p.Entry
		}
	}
	return c.ServingGeneration, retired
}

// completingTask is the task of stored whose step a completion is of. Where ran is true, it is the
// task of run, the run the caller read for the completing claim (record.Store.RunOfClaim): that
// claim's open run at the issue's generation, else its latest run there, which a completion reports
// that arrives after its run ended or its task was stopped. Where ran is false, it is the plan's one
// task that merges by itself (record.StoredPlan.MergingTasks). ok is false where that task is not a
// task of stored, or several tasks merge: the completion is of no step of the plan.
func completingTask(stored *record.StoredPlan, run record.Run, ran bool) (record.PlanTask, bool) {
	id := run.Ref.Task().String()
	if !ran {
		id = ""
		if merging := stored.MergingTasks(); len(merging) == 1 {
			id = merging[0]
		}
	}
	return stored.TaskOf(id)
}
