package projection

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type Inputs struct {
	Tx           pgx.Tx
	Store        record.Store
	Project      string
	Paused       bool
	Cap          int
	Steps        []record.DesignStep
	Experiments  []config.Experiment
	Claims       []supervise.Claim
	Reports      map[claim.Token]capabilities.Report
	Wakes        []api.WakeWaiting
	Now          time.Time
	SlotRule     record.SlotRule
	HolderClaims []record.HolderClaim
	ChildWaits   blockers.ChildWaits
}

type ObservedInputs struct {
	Tx         pgx.Tx
	Store      record.Store
	Project    string
	Cap        int
	Steps      []record.DesignStep
	Claims     []supervise.Claim
	Now        time.Time
	ChildWaits blockers.ChildWaits
}

func Project(ctx context.Context, in Inputs) (api.State, error) {
	rows, err := projectRows(ctx, in)
	if err != nil {
		return api.State{}, err
	}
	pending, err := in.Store.PendingStatusWrites(ctx, in.Tx, in.Project)
	if err != nil {
		return api.State{}, err
	}
	held, err := in.Store.HeldRows(ctx, in.Tx, in.Project, "", in.Now)
	if err != nil {
		return api.State{}, err
	}
	giveUps, err := in.Store.OpenIntakeGiveUps(ctx, in.Tx, in.Project, stateNewestGiveUps)
	if err != nil {
		return api.State{}, err
	}
	projected, err := render(ctx, in, rows, func(string) bool { return true })
	if err != nil {
		return api.State{}, err
	}
	projected.WakesWaiting = api.PacedWakes(in.Wakes)
	known := make(map[string]struct{}, len(rows.issues))
	for _, issue := range rows.issues {
		known[issue.Key] = struct{}{}
	}
	projected.PendingStatusWrites = make([]api.PendingStatusWrite, 0, len(pending))
	for _, row := range pending {
		if _, recorded := known[row.Issue]; !recorded {
			continue
		}
		projected.PendingStatusWrites = append(projected.PendingStatusWrites, api.PendingStatusWrite{
			Issue:     row.Issue,
			Payload:   row.Payload,
			Attempts:  row.Attempts,
			NextAt:    row.NextAt,
			LastError: row.LastError,
		})
	}
	projected.HeldOutboxRows = make([]api.HeldOutboxRow, len(held))
	for i, row := range held {
		projected.HeldOutboxRows[i] = api.HeldOutboxRow{
			ID:            row.ID,
			Kind:          string(row.Kind),
			Issue:         row.Issue,
			WaitedSeconds: max(0, int64(in.Now.Sub(row.NextAt).Seconds())),
			WaitsOn:       row.WaitsOn,
		}
	}
	projected.IntakeGiveUps = intakeGiveUpsView(giveUps)
	return projected, nil
}

// ProjectIssue projects what Project projects of one issue and nothing of the project, from the rows of the issue, of its tree, of the workers of its runs and of the admission.
func ProjectIssue(ctx context.Context, in Inputs, issue string, claimsOf IssueClaims) (api.State, error) {
	rows, err := issueRows(ctx, in, issue, claimsOf)
	if err != nil {
		return api.State{}, err
	}
	projected, err := render(ctx, in, rows, func(key string) bool { return key == issue })
	return api.State{Issues: projected.Issues}, err
}

func render(ctx context.Context, in Inputs, rows stateRows, showIssue func(string) bool) (api.State, error) {
	issues, slots, judged, claims := rows.issues, rows.slots, rows.judged, rows.claims
	lingering := make(map[string]bool)
	for _, issue := range issues {
		if issue.Lingers() {
			lingering[issue.Key] = true
		}
	}
	place := declaredPlaces(in.Experiments)
	checks := make(map[string][]api.CheckView, len(rows.checks))
	for _, check := range rows.checks {
		checks[check.Issue] = append(checks[check.Issue], checkView(check))
	}
	runsByIssue := byIssue(rows.runs, func(run record.Run) string { return run.Ref.Issue() })
	retainedWaitsByIssue := byIssue(rows.retainedWaits, func(run record.Run) string { return run.Ref.Issue() })
	entriesByIssue := byIssue(rows.entryRuns, func(run record.ProjectedRun) string { return run.Ref.Issue() })
	claimWakes := api.ClaimWakes(in.Wakes)
	claimsByToken := make(map[claim.Token]supervise.Claim, len(claims))
	for _, current := range claims {
		claimsByToken[current.Token] = current
	}
	projectToken, _ := claim.ProjectToken(in.Project)

	claimViews := make(map[claim.Token]api.ClaimView, len(claims))
	for _, current := range claims {
		if current.Locator != nil {
			if err := current.Locator.Validate(); err != nil {
				return api.State{}, fmt.Errorf("project claim %s: %w", current.Token, err)
			}
		}
		view := api.ClaimViewOf(current)
		view.UpdateState = api.UpdateStateOf(current)
		if wake, waits := claimWakes[current.Token]; waits {
			view.Wake = &wake
		}
		if report, reported := in.Reports[current.Token]; reported {
			view.Capabilities = api.CapabilityReportViewOf(report)
		}
		claimViews[current.Token] = view
	}

	listed, unrecorded := listIssues(issues, rows.phases, entriesByIssue, slots, claims, projectToken, claimViews, showIssue)

	projected := api.State{Issues: make(map[string]api.Issue, len(issues)+len(unrecorded))}
	for _, issue := range issues {
		if !showIssue(issue.Key) {
			continue
		}
		entry := listed[issue.Key]
		priority := api.PriorityView(issue.Priority)
		view := api.Issue{
			Key:           issue.Key,
			Generation:    issue.Generation,
			Status:        issue.Status,
			Repo:          issue.Repo,
			DefaultBranch: issue.DefaultBranch,
			LingerUntil:   issue.LingerUntil,
			Ancestry:      issue.Ancestry,
			Priority:      &priority,
			Workers:       map[claim.Role]api.PhaseView{},
		}
		for _, start := range rows.waitingForPod[issue.Key] {
			view.StartWaitsForPod = append(view.StartWaitsForPod, api.StartWaitView{Role: start.Role, Token: start.Token})
		}
		if issue.Resolved.Known {
			resolved := api.PriorityView(issue.Resolved.Priority)
			view.ResolvedPriority, view.PriorityFrom = &resolved, issue.Resolved.From
		}
		if corrected := issue.RepoCorrection; corrected != nil {
			at := corrected.At
			view.RepoBefore, view.RepoCorrectedAt = corrected.Before, &at
		}
		if change := issue.RepoChange; change != nil {
			view.RepoChangePending, view.RepoChangeReason = change.Pending, change.Reason
		}
		view.ClaimLeft = api.ClaimLeftViewOf(issue.ClaimLeft)
		entry.putListed(&view, claimViews)
		tasks := rows.tasks[issue.Key]
		// An issue imported into Dispatch's task workflow runs its plan in Dispatch: the plan, plan tasks
		// and runs the daemon keeps of it are the copy the import read. So it shows none of the plan's
		// moves (the plan in force, each task's last movement and its worker). The goal view (api
		// readNativeGoalPlans) takes the plan, each task's state and its movement from Dispatch, and a
		// task's worker from the daemon's claim of the launch Dispatch names.
		planMoves := !rows.imported[issue.Key]
		if !planMoves {
			view.MarkTaskWorkflowImported()
		}
		if current, found := rows.plans[issue.Key]; found && planMoves {
			view.Plan = &api.PlanView{Document: current.ArtifactID, Version: current.Version, Source: current.Source}
		}
		if shown, live := entry.workers[claim.RoleImplementer]; live && shown.row != nil {
			if planned := countedTask(issue.Key, issue.Generation, tasks, shown); planned != nil {
				worker := view.Workers[claim.RoleImplementer]
				worker.Pass, worker.BackwardMoves = planned.Counts.Pass, planned.Counts.BackwardMoves
				view.Workers[claim.RoleImplementer] = worker
			}
		}
		view.Assignments = assignmentViews(rows.assignments, issue.Key, issue.Tree, place)
		view.MemoryGroup, view.MemoryDrawMode, view.MemoryDrawnAt = memoryOf(view.Assignments)
		if issue.Hold != nil {
			view.HeldFrom = string(issue.Hold.From)
			if !lingering[issue.Tree] {
				view.HoldReason = string(issue.Hold.Reason)
			}
		}
		if goal, found := rows.goals[issue.Key]; found && claim.IsTreeRoot(issue.Key, issue.Tree) {
			view.Goal = &api.GoalView{OpenedAt: goal.OpenedAt, NextCheckAt: goal.DueAt}
		}

		phases := rows.phases[issue.Key]
		issueRuns := runsByIssue[issue.Key]
		if rows.imported[issue.Key] {
			for _, run := range retainedWaitsByIssue[issue.Key] {
				wait := api.WaitViewOf(run)
				var attempt string
				var launch int64
				if err := in.Tx.QueryRow(ctx, `select attempt::text, launch from task_agent_launches
					where issue = $1 and claim_token = $2 and launch > 1 order by launch desc limit 1`, issue.Key, string(wait.Claim)).Scan(&attempt, &launch); err == nil {
					wait.Kind, wait.TaskAttempt, wait.TaskLaunch = "task", attempt, uint64(launch)
				}
				view.Waits = append(view.Waits, wait)
			}
		} else {
			for _, run := range issueRuns {
				if run.Wait == nil || run.Wait.EndedAt != nil {
					continue
				}
				cause, err := record.WaitEndCause(ctx, in.Store, in.Tx, issue, run)
				if err != nil {
					return api.State{}, err
				}
				if cause == "" {
					view.Waits = append(view.Waits, api.WaitViewOf(run))
				}
			}
		}
		role := issue.RunWorkerAt(issueRuns, "", issue.Phase)
		stepRun, stepOpen := issue.RunAt(issueRuns, "", issue.Phase)
		workerEntry := func(role claim.Role) claimEntry {
			if stepOpen && stepRun.Role == role {
				if token, ours := stepRun.ClaimOf(projectToken); ours {
					return entryOf(claimsByToken[token], role)
				}
			}
			token, err := claim.NewToken(projectToken, issue.Key, role)
			if err != nil {
				return claimEntry{}
			}
			held, found := claimsByToken[token]
			if !found {
				return claimEntry{}
			}
			return entryOf(held, role)
		}
		if role == claim.RoleArchitect {
			view.PhaseEntry, view.GivenEntry = record.ArchitectRow(phases).Entry, workerEntry(role).given
		} else if role != "" && stepOpen {
			view.PhaseEntry, view.GivenEntry = stepRun.Entry.Entry, workerEntry(role).given
		} else if role != "" {
			view.GivenEntry = workerEntry(role).given
		}
		if len(tasks) == 0 || !slices.ContainsFunc(issue.Running, func(step record.RunningStep) bool { return step.Phase == issue.Phase }) {
			view.PhaseEntryRole = role
		}
		handshakeRole := role
		if claim.IsTreeRoot(issue.Key, issue.Tree) {
			handshakeRole = claim.RoleArchitect
		}
		if handshakeRole != "" {
			view.EntryQueuedAt, view.EntryConfirmedAt = handshakeTimes(workerEntry(handshakeRole).handshake, issue.Generation)
		}

		if len(tasks) != 0 {
			var verifying string
			var verifies, verifyingRead bool
			view.Tasks = make([]api.TaskView, len(tasks))
			taskMovements := rows.movements[issue.Key]
			taskActs := rows.acts[issue.Key]
			for i := range tasks {
				task := &tasks[i]
				act := taskActs[task.Task]
				shown := &view.Tasks[i]
				*shown = taskView(&issue, task, act, entriesByIssue[issue.Key], issueRuns, projectToken)
				if moved := taskMovements[task.Task]; planMoves && !moved.IsZero() {
					shown.LastMovedAt = new(moved.UTC())
				}
				if run, found := record.RunOfStep(issueRuns, issue.Key, act); planMoves && found && run.Ref.Generation() == issue.Generation {
					if token, ours := run.ClaimOf(projectToken); ours {
						worker := claimViews[token]
						shown.WorkerState = worker.State
						if worker.InTurn != nil {
							inTurn := *worker.InTurn
							shown.WorkerInTurn = &inTurn
						}
					}
				}
				if task.State == record.TaskRunning {
					shown.PhaseEntry, shown.GivenEntry, shown.PhaseEntryRole = taskEntry(&issue, task.Task, phases, issueRuns, claimsByToken, projectToken)
				}
				if view.Tasks[i].Wait == string(record.StepWaitVerifying) {
					if !verifyingRead {
						verifying, verifies = (&record.StoredPlan{Tasks: tasks}).VerifyingTask()
						verifyingRead = true
					}
					if verifies {
						view.Tasks[i].WaitsFor = &api.AgentStepView{Task: verifying}
					}
				}
			}
		}

		gates := rows.gates[issue.Key]
		gate := record.SpecGate(gates)
		if gate != nil {
			view.DesignGate = &api.GateView{
				ArtifactID:      gate.ArtifactID,
				CurrentVersion:  gate.LatestVersion,
				ApprovedVersion: gate.ApprovedVersion,
			}
		}
		if issue.Key == issue.Tree {
			view.GatedSteps = api.GatedStepViewsOf(record.TreeSteps(in.Steps, gates), gates)
		}
		if open := checks[issue.Key]; len(open) > 0 {
			view.ProductionChecks = open
			view.Check = &open[len(open)-1]
		}
		projected.Issues[issue.Key] = view
	}

	for _, key := range unrecorded {
		if !showIssue(key) {
			continue
		}
		entry := listed[key]
		view := api.Issue{
			Key:     key,
			Status:  string(api.Unrecorded),
			Workers: map[claim.Role]api.PhaseView{},
		}
		entry.putListed(&view, claimViews)
		projected.Issues[key] = view
	}

	own := make([]record.Issue, 0, len(issues))
	for _, issue := range issues {
		if issue.Project == in.Project {
			own = append(own, issue)
		}
	}
	projected.Admission = api.AdmissionOf(judged.Block)
	facts, line, trees := judged.Facts, judged.Line, judged.Live
	type bandPart struct {
		band string
		part record.LinePart
	}
	parts := make(map[bandPart]int)
	returnsAhead := make(map[string]int)
	for _, entry := range line {
		if entry.Band != "" {
			parts[bandPart{entry.Band, entry.Part}]++
			if entry.Part == record.PartReturned && parts[bandPart{entry.Band, record.PartStarting}] == 0 {
				returnsAhead[entry.Band]++
			}
		}
	}
	for i, entry := range line {
		key := entry.Issue.Key
		view, shown := projected.Issues[key]
		if !shown {
			continue
		}
		holds := entry.Holds
		standsIn := bandPart{entry.Band, entry.Part}
		view.WaitingLine = &api.WaitingLineView{
			Place: i + 1, Length: len(line),
			Part: entry.Part.String(), Kind: entry.Kind.String(),
			PartPlace: entry.PartPlace,
			HoldsSlot: &holds,
			WaitingOn: entry.WaitingOn,
		}
		if entry.Band != "" {
			view.WaitingLine.PartLength = parts[standsIn]
			if judged.Block.Rank.Setting == record.PriorityFirst {
				placed := api.PriorityView(entry.Priority)
				view.WaitingLine.Priority = &placed
			}
		}
		if entry.Part == record.PartStarting {
			view.WaitingLine.OwnRank, view.WaitingLine.RootKey = entry.Issue.Rank, entry.Issue.Tree
			view.WaitingLine.LegacyRootRank = listed[entry.Issue.Tree].boardRank
		}
		if !entry.Since.IsZero() {
			since := entry.Since
			view.WaitingLine.Since = &since
		}
		switch {
		case facts.RankFallback:
			view.WaitingLine.Reason = fallbackLineReason(entry)
		case entry.Band == "" && facts.RankRanked > 0:
			view.WaitingLine.Reason = unrankedLineReason(facts.RankRanked)
		case entry.ReadyTaskWork && entry.Band != "":
			view.WaitingLine.Reason = readyTaskLineReason(view.WaitingLine.Place, view.WaitingLine.Length)
		default:
			view.WaitingLine.Reason = waitingLineReason(entry, view.WaitingLine.PartLength, returnsAhead[entry.Band])
		}
		view.WaitingLine.Reason = operatorHeldReason(view.WaitingLine.Reason, entry, facts.Lifecycles)
		projected.Issues[key] = view
	}
	reading, holders := blockers.SlotsReading(blockers.SlotsInputs{
		Cap: in.Cap, Issues: judged.Issues, Slots: slots, Rows: judged.Rows, Facts: facts, Line: line,
		Blocked: projected.Admission.Blocked, Claims: in.HolderClaims,
	})
	projected.Admission.Slots = &reading
	for key, holder := range holders {
		view, shown := projected.Issues[key]
		if !shown || view.Slot == nil {
			continue
		}
		slot := *view.Slot
		slot.State, slot.Since = string(holder.State), holder.Since
		view.Slot = &slot
		projected.Issues[key] = view
	}
	ownByKey := make(map[string]record.Issue, len(own))
	for _, issue := range own {
		ownByKey[issue.Key] = issue
	}
	for _, issue := range own {
		view, shown := projected.Issues[issue.Key]
		if !shown {
			continue
		}
		view.Rank = issue.Rank
		if root, recorded := ownByKey[issue.Tree]; recorded {
			view.RootRank = root.Rank
		}
		projected.Issues[issue.Key] = view
	}
	running := record.RunningRoots(own, facts)
	whyStates(&projected, own, running, judged.Rows, facts)
	for _, issue := range own {
		view, shown := projected.Issues[issue.Key]
		if !shown {
			continue
		}
		if !claim.IsTreeRoot(issue.Key, issue.Tree) {
			continue
		}
		_, runs := running[issue.Key]
		view.TreeRuns = &runs
		projected.Issues[issue.Key] = view
	}
	quiet := quietTrees(own, claims, in.Now)
	for _, issue := range own {
		view, shown := projected.Issues[issue.Key]
		if !shown {
			continue
		}
		if _, live := trees[issue.Tree]; !live {
			continue
		}
		measure := quiet[issue.Tree]
		movedAt, hours := measure.MovedAt, measure.Quiet.Hours()
		view.TreeMovedAt, view.QuietHours = &movedAt, &hours
		projected.Issues[issue.Key] = view
	}
	return projected, nil
}

func Observe(ctx context.Context, in ObservedInputs) (api.State, error) {
	issues, err := in.Store.Issues(ctx, in.Tx)
	if err != nil {
		return api.State{}, err
	}
	phases, err := in.Store.AllPhases(ctx, in.Tx, in.Project)
	if err != nil {
		return api.State{}, err
	}
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, issue.Key)
	}
	entryRuns, err := in.Store.ProjectionEntryRuns(ctx, in.Tx, keys)
	if err != nil {
		return api.State{}, err
	}
	entriesByIssue := byIssue(entryRuns, func(run record.ProjectedRun) string { return run.Ref.Issue() })
	slots, err := in.Store.Slots(ctx, in.Tx)
	if err != nil {
		return api.State{}, err
	}
	judged, err := blockers.JudgeAdmissionUnder(ctx, in.Tx, in.Store, in.Project, in.Steps, record.SlotRule{}, slots, in.Cap, in.Now, in.ChildWaits)
	if err != nil {
		return api.State{}, err
	}
	observeProject, _ := claim.ProjectToken(in.Project)
	listed, _ := listIssues(issues, phases, entriesByIssue, slots, in.Claims, observeProject, nil, nil)
	views := make(map[claim.Token]api.ClaimView, len(in.Claims))
	for _, current := range in.Claims {
		views[current.Token] = api.ClaimViewOf(current)
	}
	observed := api.State{Admission: api.AdmissionOf(judged.Block), Issues: make(map[string]api.Issue, len(listed))}
	for key, entry := range listed {
		view := api.Issue{Key: key}
		entry.putListed(&view, views)
		observed.Issues[key] = view
	}
	return observed, nil
}

type listedIssue struct {
	observed  record.IssueObservation
	boardRank string
	slot      *record.Slot
	architect *supervise.Claim
	workers   map[claim.Role]shownWorker
	claims    map[claim.Token]api.IssueClaimView
}

type shownWorker struct {
	claim *supervise.Claim
	row   *record.PhaseRow
	task  record.TaskID
	ran   bool
}

func byIssue[R any](runs []R, issue func(R) string) map[string][]R {
	grouped := make(map[string][]R)
	for _, run := range runs {
		key := issue(run)
		grouped[key] = append(grouped[key], run)
	}
	return grouped
}

func tasksByIssue(tasks []record.PlanTask) map[string][]record.PlanTask {
	split := make(map[string][]record.PlanTask)
	for start := 0; start < len(tasks); {
		key, end := tasks[start].Issue, start+1
		for end < len(tasks) && tasks[end].Issue == key {
			end++
		}
		group := tasks[start:end:end]
		if earlier := split[key]; earlier != nil {
			group = append(earlier, group...)
		}
		split[key] = group
		start = end
	}
	return split
}

func listIssues(issues []record.Issue, phases map[string][]record.PhaseRow, entryRuns map[string][]record.ProjectedRun, slots []record.Slot, claims []supervise.Claim, projectToken string, fullClaimViews map[claim.Token]api.ClaimView, showIssue func(string) bool) (map[string]listedIssue, []string) {
	claimsByIssue := make(map[string][]*supervise.Claim)
	for i := range claims {
		claimsByIssue[claims[i].Issue] = append(claimsByIssue[claims[i].Issue], &claims[i])
	}
	listed := make(map[string]listedIssue, len(issues))
	for _, issue := range issues {
		entry := selectIssueClaims(issue.Key, phases[issue.Key], entryRuns[issue.Key], claimsByIssue[issue.Key], projectToken)
		entry.observed, entry.boardRank = record.ObservationOf(issue), issue.Rank
		listed[issue.Key] = entry
	}
	for i := range slots {
		entry, known := listed[slots[i].Issue]
		if !known {
			continue
		}
		entry.slot = &slots[i]
		listed[slots[i].Issue] = entry
	}
	var unrecorded []string
	for i := range claims {
		current := &claims[i]
		if claim.IsController(current.Role, current.Issue, current.Tree) {
			continue
		}
		entry, known := listed[current.Issue]
		if ShowsUnrecorded(known, claimsByIssue[current.Issue]) {
			unrecorded = append(unrecorded, current.Issue)
			entry = selectIssueClaims(current.Issue, nil, nil, claimsByIssue[current.Issue], projectToken)
			entry.observed = record.IssueObservation{Phase: api.Unrecorded}
		}
		if fullClaimViews != nil && showIssue(current.Issue) {
			if entry.claims == nil {
				entry.claims = make(map[claim.Token]api.IssueClaimView)
			}
			entry.claims[current.Token] = api.IssueClaimView{Role: current.Role, Claim: fullClaimViews[current.Token]}
		}
		listed[current.Issue] = entry
	}
	return listed, unrecorded
}

func (l *listedIssue) showWorker(role claim.Role, worker shownWorker) {
	if l.workers == nil {
		l.workers = make(map[claim.Role]shownWorker, 1)
	}
	l.workers[role] = worker
}

func (l listedIssue) putListed(view *api.Issue, views map[claim.Token]api.ClaimView) {
	view.Phase, view.WaitingOn, view.StepRole = l.observed.Phase, l.observed.WaitingOn, l.observed.StepRole
	view.Generation = l.observed.Generation
	if l.observed.Tree != nil {
		view.Tree = *l.observed.Tree
	}
	if l.slot != nil {
		view.Slot = &api.SlotView{Index: l.slot.Index, AdmittedAt: l.slot.AdmittedAt}
	}
	l.putClaims(view, views)
}

func (l listedIssue) putClaims(view *api.Issue, views map[claim.Token]api.ClaimView) {
	view.Claims = l.claims
	if l.architect != nil {
		architect := views[l.architect.Token]
		view.Architect = &architect
	}
	if len(l.workers) > 0 && view.Workers == nil {
		view.Workers = make(map[claim.Role]api.PhaseView, len(l.workers))
	}
	for role, worker := range l.workers {
		shown := api.PhaseView{Claim: views[worker.claim.Token]}
		if row := worker.row; row != nil {
			shown.HandoffCommit, shown.Pass, shown.BackwardMoves = row.HandoffCommit, row.Pass, row.BackwardMoves
			if row.HandoffRecord != "" {
				shown.HandoffRecord = &api.HandoffRecordView{ID: row.HandoffRecord, Version: row.HandoffVersion}
			}
		}
		view.Workers[role] = shown
	}
}

const stateNewestGiveUps = 50

const stateGiveUpErrorRunes = 300

func intakeGiveUpsView(open record.IntakeGiveUps) api.IntakeGiveUpsView {
	view := api.IntakeGiveUpsView{
		Consumers: make([]api.IntakeGiveUpCountView, len(open.Consumers)),
		Newest:    make([]api.IntakeGiveUpView, len(open.Newest)),
	}
	for i, count := range open.Consumers {
		view.Consumers[i] = api.IntakeGiveUpCountView{Name: count.Consumer, Open: count.Open, NewestSeq: count.NewestSeq}
	}
	for i, failure := range open.Newest {
		listed := api.IntakeGiveUpView{
			ID: failure.ID, Consumer: failure.Consumer, Subject: storetext.Text(failure.Subject), StreamSeq: failure.StreamSeq,
			StoredAt: failure.StoredAt, Deliveries: failure.Deliveries, GaveUpAt: failure.GivenUpAt,
			Reason: failure.GiveUpReason, LastError: firstRunes(failure.LastError, stateGiveUpErrorRunes),
		}
		if failure.EventID != "" {
			listed.EventID = &failure.EventID
		}
		view.Newest[i] = listed
	}
	return view
}

func firstRunes(text string, n int) string {
	for offset := range text {
		if n == 0 {
			return text[:offset]
		}
		n--
	}
	return text
}

func assignmentViews(assignments map[string][]record.Assignment, key, tree string, place func(string) int) []api.AssignmentView {
	rows := assignments[key]
	if key != tree {
		rows = make([]record.Assignment, 0, len(assignments[tree])+len(rows))
		for _, row := range assignments[tree] {
			if row.Unit == string(config.ExperimentTree) {
				rows = append(rows, row)
			}
		}
		for _, row := range assignments[key] {
			if row.Unit == string(config.ExperimentIssue) {
				rows = append(rows, row)
			}
		}
	}
	if len(rows) == 0 {
		return nil
	}
	views := make([]api.AssignmentView, len(rows))
	for i, row := range rows {
		views[i] = api.AssignmentView{Experiment: row.Experiment, Variant: row.Variant, Mode: row.Mode,
			DrawnAt: row.DrawnAt, Plan: row.Plan, OwnerPlanSelected: row.OwnerPlanSelected}
	}
	slices.SortStableFunc(views, func(a, b api.AssignmentView) int {
		return cmp.Or(cmp.Compare(place(a.Experiment), place(b.Experiment)), cmp.Compare(a.Experiment, b.Experiment))
	})
	return views
}

func declaredPlaces(declared []config.Experiment) func(string) int {
	places := make(map[string]int, len(declared))
	for i, experiment := range declared {
		places[experiment.Name] = i
	}
	return func(name string) int {
		if i, found := places[name]; found {
			return i
		}
		return len(places)
	}
}

func memoryOf(views []api.AssignmentView) (string, string, *time.Time) {
	for _, view := range views {
		if view.Experiment != config.MemoryExperimentName || view.DrawnAt == nil {
			continue
		}
		group := config.MemoryVariantNone
		if view.Variant == config.MemoryVariantMemory {
			group = view.Variant
		}
		return group, view.Mode, view.DrawnAt
	}
	return "", "", nil
}

func quietTrees(own []record.Issue, claims []supervise.Claim, now time.Time) map[string]record.TreeQuiet {
	return record.QuietTrees(own, record.TreeClaimsOf(claims), now)
}

type claimEntry struct {
	given     int64
	handshake supervise.EntryHandshake
}

func entryOf(c supervise.Claim, role claim.Role) claimEntry {
	entry := claimEntry{given: c.GivenEntryOf(role)}
	if supervise.OwnRole(c.Role, role) {
		entry.handshake = c.Handshake
	}
	return entry
}

func handshakeTimes(h supervise.EntryHandshake, generation uint64) (*time.Time, *time.Time) {
	if h.Entry == 0 || h.Generation != generation {
		return nil, nil
	}
	var queued, confirmed *time.Time
	if !h.QueuedAt.IsZero() {
		at := h.QueuedAt.UTC()
		queued = &at
	}
	if !h.ConfirmedAt.IsZero() {
		at := h.ConfirmedAt.UTC()
		confirmed = &at
	}
	return queued, confirmed
}

func checkView(check record.ProductionCheck) api.CheckView {
	next := check.BoundAt
	if check.WakeAt != nil {
		next = *check.WakeAt
	}
	view := api.CheckView{
		Repo: check.Repo, PullRequest: check.Number, MergeCommit: check.MergeSHA, OpenedAt: check.OpenedAt,
		Role: string(check.Role), Looks: check.Looks, LookOpen: check.LookOpen, NextWakeAt: next, Last: check.Last,
	}
	if check.LastWakeAt != nil {
		view.LastWake = &api.CheckWakeView{Kind: check.LastWakeKind, Detail: check.LastWakeDetail, At: *check.LastWakeAt}
	}
	return view
}

func countedTask(key string, generation uint64, tasks []record.PlanTask, worker shownWorker) *record.PlanTask {
	id := worker.row.StepTask
	if id == "" {
		if !worker.ran || worker.task.Issue() != key || worker.task.Generation() != generation {
			return nil
		}
		id = worker.task.String()
	}
	for i := range tasks {
		if tasks[i].Task == id {
			return &tasks[i]
		}
	}
	return nil
}

func stepClaim(project, key string, act record.RunningStep, open []record.Run) claim.Token {
	if run, found := record.RunOfStep(open, key, act); found {
		if token, ours := run.ClaimOf(project); ours {
			return token
		}
	}
	var token claim.Token
	var err error
	if act.RunsAsAgent != "" {
		token, err = claim.AgentToken(project, key, act.RunsAsAgent)
	} else {
		token, err = claim.NewToken(project, key, act.Role)
	}
	if err != nil {
		return ""
	}
	return token
}

func taskEntry(issue *record.Issue, task string, rows []record.PhaseRow, open []record.Run, claims map[claim.Token]supervise.Claim,
	project string,
) (entry, given int64, role claim.Role) {
	at := slices.IndexFunc(issue.Running, func(step record.RunningStep) bool { return step.Task == task })
	if issue.Hold != nil || at < 0 || issue.Running[at].Held {
		return 0, 0, ""
	}
	step := issue.Running[at]
	role = step.Role
	run, running := record.RunOfStep(open, issue.Key, step)
	if running && run.Role != "" {
		role = run.Role
	}
	if role == "" {
		return 0, 0, ""
	}
	switch {
	case role == claim.RoleArchitect:
		entry = record.ArchitectRow(rows).Entry
	case running:
		entry = run.Entry.Entry
	}
	if held, found := claims[stepClaim(project, issue.Key, step, open)]; found {
		given = entryOf(held, role).given
	}
	return entry, given, role
}

func taskView(issue *record.Issue, task *record.PlanTask, act record.RunningStep, runs []record.ProjectedRun, open []record.Run, project string) api.TaskView {
	joinedReview := slices.Contains(issue.JoinedReviewTasks, task.Task)
	if act.Phase == "" && joinedReview {
		latest := int64(-1)
		for _, run := range runs {
			if run.Ref.Issue() == issue.Key && run.Ref.Generation() == issue.Generation &&
				run.Ref.Place() == task.Place.StepPlace(task.Task) && run.Ref.Starts() > latest {
				if at, ok := run.Phase(); ok {
					act.Phase, latest = at, run.Ref.Starts()
				}
			}
		}
	}
	view := api.TaskView{
		ID: task.Task, State: string(task.State), Needs: task.Needs,
		Kind: task.Place.Kind, Position: task.Place.Position, StoppedReason: task.StoppedReason,
		Counts: api.TaskCountsView{Pass: task.Counts.Pass},
	}
	if view.Needs == nil {
		view.Needs = []string{}
	}
	if task.Place.Started() || task.Branch != "" {
		view.Branch = task.BranchOf(issue.Key)
	}
	if task.Place.Started() {
		view.Phase = string(act.Phase)
		if task.State == record.TaskPassed || task.State == record.TaskDone || task.State == record.TaskLeft {
			view.Phase = string(phase.Done)
		}
	}
	switch task.State {
	case record.TaskRunning, record.TaskHeld, record.TaskStopped:
		view.Role, view.Agent, view.Claim = string(act.Role), string(act.Agent), stepClaim(project, issue.Key, act, open)
	}
	if task.State == record.TaskHeld {
		view.HoldReason = string(task.HoldReason)
	}
	if task.State == record.TaskRunning {
		view.Wait = string(task.StepWait)
		if task.StepWait == record.StepWaitAgent && act.Agent != "" {
			view.WaitsFor = &api.AgentStepView{Agent: string(act.Agent)}
			if at := slices.IndexFunc(issue.Running, func(step record.RunningStep) bool { return step.Agent == act.Agent }); at >= 0 {
				running := issue.Running[at]
				view.WaitsFor.Task, view.WaitsFor.Position = running.Task, running.Place.Position
			}
		}
	}
	if task.State == record.TaskPassed && task.StepWait == record.StepWaitVerifying {
		view.Wait = string(task.StepWait)
	}
	return view
}
