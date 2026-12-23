// Package projection joins durable workflow facts into the daemon state response.
package projection

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Inputs are the facts one projection is built from: the transaction it reads through, the
// store it reads with, and the project's own live and durable values as the caller holds them
// at that moment.
//
// They are one value rather than a run of positional arguments because a reader of a call site
// sees which fact each one is, and a fact added to the projection moves no call that does not
// hold it.
type Inputs struct {
	Tx           pgx.Tx
	Store        record.Store
	Project      string
	Issue        string
	Cap          int
	Steps        []record.DesignStep
	Experiments  []config.Experiment
	Claims       []supervise.Claim
	ClaimsOf     func(issues []record.Issue, liveRoots map[string]struct{}) ([]supervise.Claim, error)
	Stranded     []supervise.Claim
	Reports      map[claim.Token]capabilities.Report
	Wakes        []api.WakeWaiting
	Now          time.Time
	SlotRule     record.SlotRule
	HolderClaims []record.HolderClaim
}

// ObservedInputs are the facts the observed view's part of the state is built from (Observe): the
// fields of Inputs that it reads, each the same fact as the field of Inputs of the same name. They
// are a value of their own so that the parameter's type says what Observe reads, and the facts of
// the full state alone (Inputs' Experiments, Stranded, Reports, Wakes and HolderClaims) cannot
// reach it. It names no slot rule: the observed view is the daemon's alone, read under the
// daemon's own rule (Inputs.SlotRule's zero value).
type ObservedInputs struct {
	Tx      pgx.Tx
	Store   record.Store
	Project string
	Cap     int
	Steps   []record.DesignStep
	Claims  []supervise.Claim
	Now     time.Time
}

// Project joins durable issue facts to current supervision claims for GET /legion/v1/state. The
// role whose phase entry and given entry each issue's view carries is the role that works its
// current phase (its running step's open run there, record.Issue.RunWorkerAt, or the role of
// that phase on today's line where none runs), the phase entry is the one that role's open run
// raised, or the architect's own phases row's, since the architect runs no step, and the two
// handshake times beside them are that role's claim's,
// but for a tree's own root, whose times are its architect's claim's in every phase
// (supervise.Claim.Handshake).
// When Issue is set it builds only that issue's view; admission still reads the whole project.
func Project(ctx context.Context, in Inputs) (api.State, error) {
	issues, err := in.Store.Issues(ctx, in.Tx)
	if err != nil {
		return api.State{}, err
	}
	showIssue := func(key string) bool { return in.Issue == "" || key == in.Issue }
	knownIssues := make(map[string]struct{}, len(issues))
	keys := make([]string, 0, len(issues))
	lingering := make(map[string]bool)
	for _, issue := range issues {
		knownIssues[issue.Key] = struct{}{}
		keys = append(keys, issue.Key)
		if issue.Lingers() {
			lingering[issue.Key] = true
		}
	}
	assignments, err := in.Store.Assignments(ctx, in.Tx, in.Project)
	if err != nil {
		return api.State{}, err
	}
	planTasks, err := in.Store.PlanTasksOf(ctx, in.Tx, in.Project)
	if err != nil {
		return api.State{}, err
	}
	tasksOf := make(map[string][]record.PlanTask)
	for start := 0; start < len(planTasks); {
		key := planTasks[start].Issue
		end := start + 1
		for end < len(planTasks) && planTasks[end].Issue == key {
			end++
		}
		tasksOf[key] = planTasks[start:end]
		start = end
	}
	var acts map[string]map[string]record.RunningStep
	if len(planTasks) != 0 {
		acts, err = in.Store.TaskActsOf(ctx, in.Tx, in.Project)
		if err != nil {
			return api.State{}, err
		}
	}
	place := declaredPlaces(in.Experiments)
	slots, err := in.Store.Slots(ctx, in.Tx)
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
	waitingForPod, err := in.Store.StartsWaitingForPodSince(ctx, in.Tx, in.Project)
	if err != nil {
		return api.State{}, err
	}
	giveUps, err := in.Store.OpenIntakeGiveUps(ctx, in.Tx, in.Project, stateNewestGiveUps)
	if err != nil {
		return api.State{}, err
	}
	openChecks, err := in.Store.OpenProductionChecks(ctx, in.Tx)
	if err != nil {
		return api.State{}, err
	}
	checks := make(map[string][]api.CheckView, len(openChecks))
	for _, check := range openChecks {
		checks[check.Issue] = append(checks[check.Issue], checkView(check))
	}
	phases, err := in.Store.AllPhases(ctx, in.Tx, in.Project)
	if err != nil {
		return api.State{}, err
	}
	shownKeys := keys
	if in.Issue != "" {
		shownKeys = nil
		if _, recorded := knownIssues[in.Issue]; recorded {
			shownKeys = []string{in.Issue}
		}
	}
	pullRequests, err := in.Store.ProjectionPullRequests(ctx, in.Tx, shownKeys)
	if err != nil {
		return api.State{}, err
	}
	runs, err := in.Store.OpenRuns(ctx, in.Tx, shownKeys)
	if err != nil {
		return api.State{}, err
	}
	runsByIssue := byIssue(runs)
	entryRuns, err := in.Store.EntryRuns(ctx, in.Tx, keys)
	if err != nil {
		return api.State{}, err
	}
	entriesByIssue := byIssue(entryRuns)
	gatesOf, err := in.Store.Gates(ctx, in.Tx, keys)
	if err != nil {
		return api.State{}, err
	}
	refusals, err := in.Store.BranchRefusals(ctx, in.Tx, in.Project)
	if err != nil {
		return api.State{}, err
	}
	refusedBranches := make(map[string]record.BranchRefusal, len(refusals))
	for _, refusal := range refusals {
		refusedBranches[refusal.Issue] = refusal
	}

	judged, err := blockers.JudgeAdmissionUnder(ctx, in.Tx, in.Store, in.Project, in.Steps, in.SlotRule, slots, in.Cap, in.Now)
	if err != nil {
		return api.State{}, err
	}
	claims := in.Claims
	if in.ClaimsOf != nil {
		if claims, err = in.ClaimsOf(issues, judged.Live); err != nil {
			return api.State{}, err
		}
	}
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

	listed, unrecorded := listIssues(issues, phases, entriesByIssue, slots, claims, projectToken, claimViews, showIssue)

	issueCount := len(issues) + len(unrecorded)
	if in.Issue != "" {
		issueCount = 1
	}
	projected := api.State{Issues: make(map[string]api.Issue, issueCount), WakesWaiting: api.PacedWakes(in.Wakes)}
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
		for _, start := range waitingForPod[issue.Key] {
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
		tasks := tasksOf[issue.Key]
		if shown, live := entry.workers[claim.RoleImplementer]; live && shown.row != nil {
			if planned := countedTask(issue.Key, issue.Generation, tasks, shown); planned != nil {
				worker := view.Workers[claim.RoleImplementer]
				worker.Pass, worker.BackwardMoves = planned.Counts.Pass, planned.Counts.BackwardMoves
				view.Workers[claim.RoleImplementer] = worker
			}
		}
		view.Assignments = assignmentViews(assignments, issue.Key, issue.Tree, place)
		view.MemoryGroup, view.MemoryDrawMode, view.MemoryDrawnAt = memoryOf(view.Assignments)
		if issue.Hold != nil {
			view.HeldFrom = string(issue.Hold.From)
			if !lingering[issue.Tree] {
				view.HoldReason = string(issue.Hold.Reason)
			}
		}
		closeWait, err := closeWaitView(issue)
		if err != nil {
			return api.State{}, err
		}
		view.CloseWait = closeWait
		if refusal, refused := refusedBranches[issue.Key]; refused {
			view.BranchRefused = &api.BranchRefusedView{Row: refusal.Row, Write: refusal.Write, Kind: refusal.Kind, Reason: refusal.Reason,
				At: refusal.RefusedAt}
		}

		rows := phases[issue.Key]
		issueRuns := runsByIssue[issue.Key]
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
			view.PhaseEntry, view.GivenEntry = record.ArchitectRow(rows).Entry, workerEntry(role).given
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

		prs := pullRequests[issue.Key]
		merge, set := prs.Merge, prs.Set
		pr := issuePullRequest(set, merge)
		own := merge
		if own == nil {
			own = pr
		}
		var reviewer record.PhaseRow
		switch {
		case len(tasks) == 0:
			reviewer = record.TaskRowNow(rows, entriesByIssue[issue.Key], issue.Key, plan.DefaultTask, claim.RoleReviewer)
		case own != nil:
			reviewer = reviewerOfTask(rows, entriesByIssue[issue.Key], issue.Key, own.Task)
		}
		view.PullRequest = pullRequestView(own, reviewerOn(reviewer, own, merge))
		view.PullRequests = setPullRequestViews(set, reviewer, merge)
		if len(tasks) == 0 {
			waitPR := roundPullRequest(set, merge)
			view.MergeWait = mergeWaitView(issue, reviewerOn(reviewer, waitPR, merge), waitPR)
		} else {
			var merging string
			var merges, mergingRead bool
			view.Tasks = make([]api.TaskView, len(tasks))
			for i := range tasks {
				task := &tasks[i]
				view.Tasks[i] = taskView(&issue, task, acts[issue.Key][task.Task], prs.Tasks[task.Task], rows, entriesByIssue[issue.Key], issueRuns, projectToken)
				if task.State == record.TaskRunning {
					shown := &view.Tasks[i]
					shown.PhaseEntry, shown.GivenEntry, shown.PhaseEntryRole = taskEntry(&issue, task.Task, rows, issueRuns, claimsByToken, projectToken)
				}
				if view.Tasks[i].MergeWait != nil || view.Tasks[i].Wait == string(record.StepWaitVerifying) {
					if !mergingRead {
						merging, merges = (&record.StoredPlan{Tasks: tasks}).MergingTask()
						mergingRead = true
					}
				}
				if view.Tasks[i].Wait == string(record.StepWaitVerifying) && merges {
					view.Tasks[i].WaitsFor = &api.AgentStepView{Task: merging}
				}
				if view.Tasks[i].MergeWait != nil && merges && task.Task == merging {
					view.MergeWait = view.Tasks[i].MergeWait
				}
			}
		}

		gates := gatesOf[issue.Key]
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
	rows, facts, line, trees := judged.Rows, judged.Facts, judged.Line, judged.Live
	type bandPart struct {
		band string
		part record.LinePart
	}
	parts := make(map[bandPart]int)
	for _, entry := range line {
		if entry.Band != "" {
			parts[bandPart{entry.Band, entry.Part}]++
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
		returned := bandPart{entry.Band, record.PartReturned}
		switch {
		case facts.RankFallback:
			view.WaitingLine.Reason = fallbackLineReason(entry)
		case entry.Band == "" && facts.RankRanked > 0:
			view.WaitingLine.Reason = unrankedLineReason(facts.RankRanked)
		default:
			view.WaitingLine.Reason = waitingLineReason(entry, view.WaitingLine.PartLength, parts[returned])
		}
		view.WaitingLine.Reason = operatorHeldReason(view.WaitingLine.Reason, entry, facts.Lifecycles)
		projected.Issues[key] = view
	}
	reading, holders := blockers.SlotsReading(blockers.SlotsInputs{
		Cap: in.Cap, Issues: judged.Issues, Slots: slots, Rows: rows, Facts: facts, Line: line,
		Blocked: projected.Admission.Blocked, Claims: in.HolderClaims, Stranded: in.Stranded,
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
	whyStates(&projected, own, running, in.Stranded, rows, facts)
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
	projected.PendingStatusWrites = make([]api.PendingStatusWrite, 0, len(pending))
	for _, row := range pending {
		if _, known := knownIssues[row.Issue]; !known {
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

// Observe is the part of the state that the observed view of the state route reads
// (api.StateSource.ObservedState), read through in.Tx, the caller's repeatable-read transaction:
// all of that part but its daemon block and its settings, which the caller sets as it sets them on
// the full state (Project). The admission block is the full state's own: the same judgement
// (blockers.JudgeAdmission) over the same reads, unfiltered and in the same order, but for the
// slots reading (api.Admission.Slots), which only the full state serves, since it is for `legion
// state` alone and reads the holders' claims and the stranded judgement, which this read leaves
// out. The issues are every issue the full state lists, each with the members the definition of
// the full state's views decides (listIssues), put on by the function that puts them on the full
// state's issues (putListed), and each claim view as api.ClaimViewOf builds it. Every other member
// of an issue is empty. It reads the issues, the project's phase rows and entry runs in one
// statement each, the slots and what admission reads. It makes no statement for any one issue.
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
	entryRuns, err := in.Store.EntryRuns(ctx, in.Tx, keys)
	if err != nil {
		return api.State{}, err
	}
	entriesByIssue := byIssue(entryRuns)
	slots, err := in.Store.Slots(ctx, in.Tx)
	if err != nil {
		return api.State{}, err
	}
	judged, err := blockers.JudgeAdmission(ctx, in.Tx, in.Store, in.Project, in.Steps, slots, in.Cap, in.Now)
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

func byIssue(runs []record.Run) map[string][]record.Run {
	grouped := make(map[string][]record.Run)
	for _, run := range runs {
		key := run.Ref.Issue()
		grouped[key] = append(grouped[key], run)
	}
	return grouped
}

func listIssues(issues []record.Issue, phases map[string][]record.PhaseRow, entryRuns map[string][]record.Run, slots []record.Slot, claims []supervise.Claim, projectToken string, fullClaimViews map[claim.Token]api.ClaimView, showIssue func(string) bool) (map[string]listedIssue, []string) {
	byToken := make(map[claim.Token]*supervise.Claim, len(claims))
	for i := range claims {
		byToken[claims[i].Token] = &claims[i]
	}
	listed := make(map[string]listedIssue, len(issues))
	for _, issue := range issues {
		entry := listedIssue{observed: record.ObservationOf(issue), boardRank: issue.Rank}
		rows := phases[issue.Key]
		runs := entryRuns[issue.Key]
		for _, role := range record.IssueRoles(rows) {
			var now record.PhaseRow
			var chose record.Run
			var ran bool
			if role == claim.RoleArchitect {
				now = record.ArchitectRow(rows)
			} else {
				now, chose, ran = record.RoleRowNowRun(rows, runs, issue.Key, role)
			}
			at := slices.IndexFunc(rows, func(row record.PhaseRow) bool {
				return row.Role == role && row.StepTask == now.StepTask && row.StepPlace == now.StepPlace
			})
			if at < 0 {
				continue
			}
			row := &rows[at]
			token := row.Claim
			if role != claim.RoleArchitect {
				run := chose
				if !ran {
					run, _ = record.RoleEntryRun(runs, issue.Key, role)
				}
				worker, ofProject := run.ClaimOf(projectToken)
				if !ofProject {
					own, err := claim.NewToken(projectToken, issue.Key, role)
					if err != nil {
						continue
					}
					worker = own
				}
				token = worker
			}
			shown, live := byToken[token]
			if !live {
				continue
			}
			if role == claim.RoleArchitect {
				entry.architect = shown
				continue
			}
			entry.showWorker(role, shownWorker{claim: shown, row: row, task: chose.Ref.Task(), ran: ran})
		}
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
		if !known {
			unrecorded = append(unrecorded, current.Issue)
			entry = listedIssue{observed: record.IssueObservation{Phase: api.Unrecorded}}
		}
		if fullClaimViews != nil && showIssue(current.Issue) {
			if entry.claims == nil {
				entry.claims = make(map[claim.Token]api.IssueClaimView)
			}
			entry.claims[current.Token] = api.IssueClaimView{Role: current.Role, Claim: fullClaimViews[current.Token]}
		}
		if current.Role == claim.RoleArchitect {
			if entry.architect == nil {
				entry.architect = current
			}
		} else if _, shown := entry.workers[current.Role]; !shown {
			entry.showWorker(current.Role, shownWorker{claim: current})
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

func mergeWaitView(issue record.Issue, reviewer record.PhaseRow, pr *record.PullRequest) *api.MergeWaitView {
	if !classify.RoundWaitsOnMergeState(issue.Phase, issue.ReviewRoundOpen(), reviewer, pr) {
		return nil
	}
	view := &api.MergeWaitView{WaitsOn: pr.HeadSHA, MergeState: string(pr.MergeState)}
	if read := pr.StateReadAt; !read.IsZero() {
		view.StateReadAt = &read
	}
	if updated := pr.HeadUpdatedAt; !updated.IsZero() {
		view.HeadUpdatedAt = &updated
	}
	view.CheckRuns = len(classify.HeadRuns(*pr))
	if reviewer.Decision != nil {
		view.ToldHead, view.ToldState = reviewer.Decision.ToldStuckHead, string(reviewer.Decision.ToldStuckState)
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

func reviewerOfTask(rows []record.PhaseRow, runs []record.Run, issue, task string) record.PhaseRow {
	var latest record.Run
	for _, run := range runs {
		if run.Ref.Issue() == issue && run.Ref.Task().String() == task && run.Role == claim.RoleReviewer &&
			run.Entry.Entry > latest.Entry.Entry {
			latest = run
		}
	}
	if latest.Ref.Kind() == "" {
		return record.PhaseRow{}
	}
	row, _ := record.StepRowOf(rows, latest.Role, latest.Ref.Task().String(), latest.Ref.Place().Place)
	return row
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

func taskView(issue *record.Issue, task *record.PlanTask, act record.RunningStep, pr *record.PullRequest, rows []record.PhaseRow, runs, open []record.Run, project string) api.TaskView {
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
	if pr != nil {
		reviewer := reviewerOfTask(rows, runs, issue.Key, task.Task)
		view.PullRequest = pullRequestView(pr, reviewer)
		if task.State == record.TaskRunning && task.StepWait == record.StepWaitNone && (act.Phase == phase.Reviewing || joinedReview) {
			round := record.Issue{Phase: act.Phase}
			if joinedReview {
				round.JoinedReviewTasks = []string{task.Task}
			}
			view.MergeWait = mergeWaitView(round, reviewer, pr)
		}
	}
	return view
}

func pullRequestView(pr *record.PullRequest, reviewer record.PhaseRow) *api.PullRequestView {
	if pr == nil {
		return nil
	}
	view := &api.PullRequestView{
		Repo:       pr.Repo,
		Number:     pr.Number,
		Head:       pr.HeadSHA,
		State:      string(pr.State),
		MergeState: string(pr.MergeState),
	}
	if reviewer.Decision != nil {
		view.ReviewDecision = reviewer.Decision.State
	}
	return view
}

func issuePullRequest(set []record.PullRequest, merge *record.PullRequest) *record.PullRequest {
	var newest *record.PullRequest
	for at := range set {
		if pr := &set[at]; pr.State == record.PullRequestOpen && (newest == nil || pr.ChangedAfter(newest)) {
			newest = pr
		}
	}
	if newest != nil {
		return newest
	}
	return merge
}

func roundPullRequest(set []record.PullRequest, merge *record.PullRequest) *record.PullRequest {
	var newest *record.PullRequest
	for at := range set {
		pr := &set[at]
		if pr.State != record.PullRequestOpen || pr.Draft && pr.Linked &&
			(merge == nil || pr.Number != merge.Number || !strings.EqualFold(pr.Repo, merge.Repo)) {
			continue
		}
		if newest == nil || pr.ChangedAfter(newest) {
			newest = pr
		}
	}
	if newest != nil {
		return newest
	}
	return merge
}

func reviewerOn(reviewer record.PhaseRow, pr, merge *record.PullRequest) record.PhaseRow {
	switch {
	case pr == nil, merge == nil && !pr.Linked,
		merge != nil && pr.Number == merge.Number && strings.EqualFold(pr.Repo, merge.Repo):
		return reviewer
	case pr.Linked:
		reviewer.Decision = pr.ReviewDecision
		return reviewer
	}
	return record.PhaseRow{}
}

func setPullRequestViews(set []record.PullRequest, reviewer record.PhaseRow, merge *record.PullRequest) []api.SetPullRequestView {
	if len(set) == 0 {
		return nil
	}
	views := make([]api.SetPullRequestView, len(set))
	for at := range set {
		pr := &set[at]
		views[at] = api.SetPullRequestView{PullRequestView: *pullRequestView(pr, reviewerOn(reviewer, pr, merge)), Task: pr.Task, Linked: pr.Linked}
	}
	return views
}
