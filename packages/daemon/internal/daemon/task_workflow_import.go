package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) prepareTaskWorkflow(ctx context.Context, issue string) error {
	stage, err := store.ReadTaskWorkflowImport(ctx, w.pool, issue)
	if err != nil || stage.ID == "" {
		return err
	}
	for stage.PendingRun != "" {
		if err := w.continueImportedRun(ctx, issue, stage); err != nil {
			return err
		}
		stage, err = store.ReadTaskWorkflowImport(ctx, w.pool, issue)
		if err != nil {
			return err
		}
	}
	if stage.Imported {
		return w.forwardTaskWorkflowReports(ctx, issue, stage.Payload)
	}
	var input dispatch.TaskWorkflowImport
	source, err := decodeTaskImportSource(issue, stage)
	if err != nil {
		return err
	}
	if stage.Payload == nil {
		team, err := store.ReserveImportedTaskTeam(ctx, w.pool, issue)
		if err != nil {
			return err
		}
		var gaps []store.UncountedRunGap
		input, gaps, err = w.convertStagedTasks(ctx, issue, team, &stage, source, true)
		for _, gap := range gaps {
			w.log.Warn(uncountedRunGapLine, "issue", issue, "task", gap.Task, "step", gap.Place, "reason", gap.Reason)
		}
		if err != nil {
			return err
		}
		body, err := json.Marshal(input)
		if err != nil {
			return err
		}
		stage.Payload, err = store.KeepTaskWorkflowImport(ctx, w.pool, issue, stage, body)
		if err != nil {
			return err
		}
	}
	if err := json.Unmarshal(stage.Payload, &input); err != nil {
		return fmt.Errorf("decode saved import of %s: %w", issue, err)
	}
	var receiptBody json.RawMessage
	if input.Plan != nil || input.PersonWait != nil {
		client, ok := w.dispatch.(dispatch.TaskWorkflowImportClient)
		if !ok {
			return fmt.Errorf("task workflow import unavailable for %s", issue)
		}
		receipt, err := client.ImportTaskWorkflow(ctx, issue, stage.Payload)
		if err != nil {
			return err
		}
		var planID string
		if input.Plan != nil {
			planID = input.Plan.ID
		}
		if receipt.ID != stage.ID || receipt.Plan != planID {
			return fmt.Errorf("Dispatch returned another import receipt for %s", issue)
		}
		if err := w.verifyImportedTaskEvidence(ctx, issue, input); err != nil {
			return err
		}
		receiptBody, err = json.Marshal(receipt)
		if err != nil {
			return err
		}
	}
	if err := store.CompleteTaskWorkflowImport(ctx, w.pool, issue, stage.ID, receiptBody, source.processes(issue, input),
		source.openedUncountedRuns(issue, input)...); err != nil {
		return err
	}
	return w.forwardTaskWorkflowReports(ctx, issue, stage.Payload)
}

const uncountedRunGapLine = "legion task import opened no run of a step the release before left running; the import gives the step no attempt"

// convertStagedTasks works out the import of the issue's staged tasks and writes nothing. Without
// askDispatch it checks a prepared branch only against the store, and leaves its pull request out.
func (w *workflowRuntime) convertStagedTasks(ctx context.Context, issue, team string, stage *store.TaskWorkflowImportStage,
	source legacyTaskWorkflow, askDispatch bool,
) (dispatch.TaskWorkflowImport, []store.UncountedRunGap, error) {
	bindings, err := store.ReadLegacyTaskBindings(ctx, w.pool, issue)
	if err != nil {
		return dispatch.TaskWorkflowImport{}, nil, err
	}
	var readSteps func() ([]report.StepRecord, error)
	if askDispatch {
		reader, ok := w.dispatch.(dispatch.TaskImportStepReader)
		source.importResultGap = func(task string, place int, role, run, reason string) {
			w.log.Warn("task import has no standing result for an ended step",
				"issue", issue, "task", task, "step", place, "run", run, "role", role, "reason", reason)
		}
		readSteps = func() ([]report.StepRecord, error) {
			if !ok {
				return nil, fmt.Errorf("original completed Steps of %s are unavailable from the Dispatch client", issue)
			}
			steps, err := reader.ReadTaskImportSteps(ctx, issue)
			if err != nil {
				return nil, fmt.Errorf("read original completed Steps of %s: %w", issue, err)
			}
			return steps, nil
		}
	}
	input, err := convertTaskWorkflowReadingSteps(issue, *stage, team, source, bindings, readSteps, func(from, to string) bool {
		repo, err := ghrepo.Parse("legacy Step repository", from)
		if err != nil {
			return false
		}
		moved, configured := w.renames().MovedTo(repo)
		return configured && strings.EqualFold(moved.String(), to) &&
			strings.EqualFold(w.currentRepository(ctx, repo).String(), to)
	})
	if err != nil {
		return dispatch.TaskWorkflowImport{}, nil, err
	}
	gaps, err := source.UncountedRunGaps(issue, stage.Generation, stage.Tasks)
	if err != nil {
		return dispatch.TaskWorkflowImport{}, nil, err
	}
	err = w.keepPreparedTaskBranches(ctx, issue, team, stage, &input, askDispatch)
	return input, gaps, err
}

// StagedTaskImport is the import that this release makes of an issue's staged tasks.
type StagedTaskImport struct {
	Generation int64
	Source     store.LegacyTaskSource
	Import     dispatch.TaskWorkflowImport
	Gaps       []store.UncountedRunGap
}

// ReadStagedTaskImport converts an issue's staged tasks with the daemon's own functions, as far as the
// store alone decides, and writes nothing. cmd/legion-store-check judges a copy of a store by it.
func ReadStagedTaskImport(ctx context.Context, pool *store.Pool, issue string) (StagedTaskImport, error) {
	stage, err := store.ReadTaskWorkflowImport(ctx, pool, issue)
	if err != nil || stage.ID == "" || stage.Imported {
		return StagedTaskImport{}, err
	}
	source, err := decodeTaskImportSource(issue, stage)
	if err != nil {
		return StagedTaskImport{}, err
	}
	w := &workflowRuntime{pool: pool}
	input, gaps, err := w.convertStagedTasks(ctx, issue, stage.ID, &stage, source, false)
	return StagedTaskImport{Generation: stage.Generation, Source: source.LegacyTaskSource, Import: input, Gaps: gaps}, err
}

// decodeTaskImportSource reads the retained source of the issue's import, with the run of each step
// the earlier release left running uncounted. The boot of that release opened such a run before this
// release's task workflow existed, so the import keeps the identity that boot gave it.
func decodeTaskImportSource(issue string, stage store.TaskWorkflowImportStage) (legacyTaskWorkflow, error) {
	var source legacyTaskWorkflow
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return legacyTaskWorkflow{}, fmt.Errorf("decode task import source of %s: %w", issue, err)
	}
	opened, err := source.LegacyTaskSource.WithUncountedRuns(issue, stage.Generation, stage.Tasks)
	if err != nil {
		return legacyTaskWorkflow{}, err
	}
	if opened, err = opened.WithFinishedUncountedSteps(issue, stage.Generation, stage.Tasks); err != nil {
		return legacyTaskWorkflow{}, err
	}
	source.LegacyTaskSource = opened.WithUncountedRunStarts()
	for i, run := range source.Runs {
		if run.StartCommit == "" && run.Uncounted && run.Kind == "step" &&
			(run.Role == string(claim.RoleReviewer) || run.Record.Type == "review") {
			source.Runs[i].StartCommit = source.reviewEntryHead(issue, run)
		}
	}
	return source, nil
}

// openedUncountedRuns are the runs decodeTaskImportSource opened that the import gives an attempt.
// Their step_starts rows are written with the import's completion.
func (s legacyTaskWorkflow) openedUncountedRuns(issue string, input dispatch.TaskWorkflowImport) []store.LegacyTaskRun {
	var opened []store.LegacyTaskRun
	for _, run := range s.Runs {
		if run.Uncounted && findImportAttempt(input.Attempts, run.ID(issue)) != nil {
			opened = append(opened, run)
		}
	}
	return opened
}

func (w *workflowRuntime) forwardTaskWorkflowReports(ctx context.Context, issue string, payload json.RawMessage) error {
	pending, err := store.ReadTaskWorkflowReports(ctx, w.pool, issue)
	if err != nil || len(pending) == 0 {
		return err
	}
	client, ok := w.dispatch.(dispatch.RunReports)
	if !ok {
		return fmt.Errorf("task report submission unavailable for %s", issue)
	}
	var input dispatch.TaskWorkflowImport
	if err := json.Unmarshal(payload, &input); err != nil {
		return fmt.Errorf("read imported launches of %s: %w", issue, err)
	}
	for _, queued := range pending {
		attempt := findImportAttempt(input.Attempts, queued.Attempt)
		if attempt == nil {
			return fmt.Errorf("report of %s has no imported attempt %s", issue, queued.Attempt)
		}
		launch := slices.IndexFunc(attempt.Launches, func(l dispatch.TaskImportLaunch) bool {
			return l.Number == queued.Launch && l.Session == queued.Session
		})
		if launch < 0 {
			return fmt.Errorf("report of %s attempt %s has no imported launch %d", issue, queued.Attempt, queued.Launch)
		}
		facts, err := importedLegacyReportFacts(input.Attempts, *attempt, queued.Facts)
		if err != nil {
			return err
		}
		write := report.Submission{
			Launch: queued.Launch, BindingID: attempt.Launches[launch].BindingID, Session: queued.Session, Facts: facts,
		}
		receipt, err := client.SubmitRunReport(ctx, issue, queued.Attempt, write)
		if err != nil {
			receipt, err = existingLegacyReport(ctx, client, issue, queued, facts, err)
			if err != nil {
				if noticeErr := api.KeepForwardReportRefusal(context.WithoutCancel(ctx), w.pool, w.records, issue, queued.Attempt, write, err, w.clockNow().UTC()); noticeErr != nil {
					return errors.Join(err, fmt.Errorf("queue the report refusal for the architect: %w", noticeErr))
				}
				return err
			}
		}
		if !receipt.Facts.SameAs(facts) && !receipt.Facts.SameAs(queued.Facts) {
			return fmt.Errorf("Dispatch returned different report facts for %s launch %d", queued.Attempt, queued.Launch)
		}
		if err := store.CompleteTaskWorkflowReport(ctx, w.pool, issue, queued, receipt); err != nil {
			return err
		}
	}
	return nil
}

func importedLegacyReportFacts(attempts []dispatch.TaskImportAttempt, attempt dispatch.TaskImportAttempt, facts report.Facts) (report.Facts, error) {
	if facts.ReturnTo == nil {
		return facts, nil
	}
	place := *facts.ReturnTo
	facts.ReturnTo = nil
	var target *dispatch.TaskImportAttempt
	for _, input := range attempt.Inputs {
		if !input.Attests {
			continue
		}
		source := findImportAttempt(attempts, input.Attempt)
		if source == nil {
			return facts, fmt.Errorf("legacy report of attempt %s names missing input attempt %s", attempt.ID, input.Attempt)
		}
		if source.LegacyTask != attempt.LegacyTask || source.LegacyPlace != place {
			continue
		}
		if target != nil {
			return facts, fmt.Errorf("legacy report of attempt %s has more than one input at step %d", attempt.ID, place)
		}
		target = source
	}
	if target == nil {
		return facts, fmt.Errorf("legacy report of attempt %s sent work to an unmapped step %d", attempt.ID, place)
	}
	facts.FailedTasks = []string{target.Task}
	return facts, nil
}

func existingLegacyReport(ctx context.Context, client dispatch.RunReports, issue string, queued store.StagedTaskWorkflowReport, submitted report.Facts, submitErr error) (report.Receipt, error) {
	var httpErr *dispatch.Error
	if !errors.As(submitErr, &httpErr) || httpErr.Status != http.StatusConflict {
		return report.Receipt{}, submitErr
	}
	held, err := client.RunReport(ctx, issue, queued.Attempt)
	if err != nil || !held.ForLaunch(issue, queued.Attempt, queued.Launch, queued.Session) ||
		(!held.Facts.SameAs(submitted) && !held.Facts.SameAs(queued.Facts)) {
		return report.Receipt{}, submitErr
	}
	return held, nil
}

type legacyTaskWorkflow struct {
	store.LegacyTaskSource
	Issue struct {
		Repo       string `json:"repo"`
		GitHubRepo string `json:"github_repo"`
	} `json:"issue"`
	PersonWait   *dispatch.TaskImportPersonWait `json:"person_wait"`
	PlanVersions []struct {
		Generation int64     `json:"generation"`
		Version    int       `json:"version"`
		Source     string    `json:"source"`
		Artifact   string    `json:"artifact_id"`
		GivenAt    time.Time `json:"given_at"`
	} `json:"plan_versions"`
	Experiments  []record.Assignment `json:"experiments"`
	Attestations []struct {
		Generation int64  `json:"generation"`
		Task       string `json:"task"`
		Attester   string `json:"attester"`
		Position   int    `json:"position"`
		Entry      int64  `json:"entry"`
		SourceHead string `json:"source_head"`
		Step       string `json:"step_id"`
		Verdict    string `json:"verdict"`
		TaskBlock  string `json:"task_block_id"`
		CheckBlock string `json:"attester_block_id"`
	} `json:"attestations"`
	PullRequests    []legacyPullRequest      `json:"pull_requests"`
	Finalizations   []legacyTaskFinalization `json:"finalizations"`
	importResultGap func(task string, place int, role, run, reason string)
}

// legacyPullRequest is a pull_requests row the release before kept for the issue.
type legacyPullRequest struct {
	Repo          string     `json:"repo"`
	Generation    int64      `json:"generation"`
	MergeSHA      string     `json:"merge_sha"`
	Number        int        `json:"number"`
	Branch        string     `json:"branch"`
	HeadSHA       string     `json:"head_sha"`
	HeadUpdatedAt *time.Time `json:"head_updated_at"`
	State         string     `json:"state"`
	MergedAsOwn   bool       `json:"merged_as_own"`
}

type legacyTaskFinalization struct {
	Task     string `json:"task"`
	Repo     string `json:"repo"`
	Number   int    `json:"number"`
	MergeSHA string `json:"merge_sha"`
}

type legacyTaskDefinition struct {
	dispatch.WorkflowTask
	Body       string `json:"body"`
	Generation int64  `json:"generation"`
	LegacyTask string `json:"legacy_task"`
	Place      int    `json:"legacy_place"`
	Kind       string `json:"legacy_kind"`
	Stopped    bool   `json:"stopped"`
}

type importedTaskRun struct {
	run        store.LegacyTaskRun
	task       legacyTaskDefinition
	historical bool
}

func convertTaskWorkflowReadingSteps(issue string, stage store.TaskWorkflowImportStage, team string, source legacyTaskWorkflow,
	bindings []store.LegacyTaskBinding, readSteps func() ([]report.StepRecord, error), confirmedRename func(from, to string) bool,
) (dispatch.TaskWorkflowImport, error) {
	var all []legacyTaskDefinition
	if err := json.Unmarshal(stage.Tasks, &all); err != nil {
		return dispatch.TaskWorkflowImport{}, fmt.Errorf("decode staged tasks of %s: %w", issue, err)
	}
	generation := int64(0)
	for _, task := range all {
		generation = max(generation, task.Generation)
	}
	plan := dispatch.TaskImportPlan{WorkflowPlan: dispatch.WorkflowPlan{
		ID: importUUID(stage.ID, "plan"), Generation: max(stage.Generation, 1), Source: "default",
	}}
	for _, version := range source.PlanVersions {
		if version.Generation == generation && version.Source == "owner" {
			plan.Source, plan.ArtifactID, plan.Version = version.Source, new(version.Artifact), new(version.Version)
		}
	}
	assigned := experiment.GroupOf(source.Experiments)
	if assigned.Plan != "owner-alone" || assigned.OwnerAlone() {
		plan.Group = assigned.Plan
	}
	definitions := make(map[legacyTaskPlace]legacyTaskDefinition)
	selected := make(map[string]legacyTaskDefinition)
	selectedByBlock := make(map[string]string)
	input := dispatch.TaskWorkflowImport{ID: stage.ID, TeamRun: team, Attempts: []dispatch.TaskImportAttempt{}, PersonWait: source.PersonWait}
	if input.PersonWait != nil {
		input.PersonWait.ID = importUUID(stage.ID, "person wait/"+input.PersonWait.AskID)
	}
	stopped := make(map[string]bool)
	for _, task := range source.Tasks {
		if task.Generation == generation && task.State == "stopped" {
			stopped[task.Task] = true
		}
	}
	for _, task := range all {
		if task.Generation != generation {
			continue
		}
		task.Kind = "step"
		definitions[legacyTaskPlace{task.LegacyTask, task.Kind, task.Place}] = task
		selected[task.ID] = task
		if task.ID == task.LegacyTask && task.BlockID != "" {
			selectedByBlock[task.BlockID] = task.ID
		}
		plan.Tasks = append(plan.Tasks, dispatch.TaskImportPlanTask{WorkflowTask: task.WorkflowTask, Text: task.Body})
		if task.Stopped || stopped[task.LegacyTask] {
			input.Stopped = append(input.Stopped, task.ID)
		}
	}
	input.Plan = &plan
	selectedWork := func(task, block string) string {
		if block != "" {
			return selectedByBlock[block]
		}
		if definition, found := selected[task]; found && definition.LegacyTask == task && definition.BlockID == "" &&
			plan.Source == "default" && task == stepplan.DefaultTask {
			return definition.ID
		}
		return ""
	}
	normalized, err := source.WithDeliveredWork(issue, stage.Generation, selectedWork, readSteps, bindings, confirmedRename)
	if err != nil {
		return dispatch.TaskWorkflowImport{}, err
	}
	source.LegacyTaskSource = normalized
	source.Runs = source.walkedStepResults(stage.Generation, all)
	live, err := source.LiveTaskLaunches(issue, stage.Generation, bindings)
	if err != nil {
		return dispatch.TaskWorkflowImport{}, err
	}
	queued, err := source.QueuedTaskRuns(issue)
	if err != nil {
		return dispatch.TaskWorkflowImport{}, err
	}
	latest := make(map[string]int)
	current := make(map[string]int)
	owned := make(map[string]string)
	var converted []importedTaskRun
	for _, run := range source.Runs {
		id := run.ID(issue)
		binding, serves := live[id]
		_, waits := queued[id]
		fromEarlier := run.Generation < stage.Generation && !serves && !waits
		originalWork := selectedWork(run.Task, run.BlockID)
		sameWork := fromEarlier && originalWork != "" && source.HasOriginalWorkBlock(run)
		historicalRetro := sameWork && hasEarlierRetroReport(run)
		historicalStep := sameWork && run.Kind == "step" && !run.CountedWorkStep() && run.PublishedCompletion
		historical := historicalRetro || historicalStep || fromEarlier && hasEarlierWorkReport(run)
		if !run.Counted() || run.Generation != stage.Generation && !serves && !waits && !historical {
			continue
		}
		key := legacyTaskPlace{run.Task, run.Kind, run.Place}
		task, found := definitions[key]
		if run.Kind == "step" && (serves || waits) {
			selectedID, stopped, err := source.SelectedTaskForRun(issue, stage.Tasks, stage.Generation, run)
			if err != nil {
				return dispatch.TaskWorkflowImport{}, err
			}
			if stopped {
				continue
			}
			task, found = selected[selectedID]
		}
		if historical && !historicalRetro {
			task, found = selected[originalWork]
			if found && historicalStep {
				task, found = definitions[legacyTaskPlace{task.LegacyTask, "step", run.Place}]
				if found && !task.matchesStepRole(run) {
					found = false
				}
			}
			if !found {
				continue
			}
		}
		if (run.Kind == "merge" || run.Kind == "retro") && run.State != "open" && run.Record.Result == "" {
			if source.importResultGap != nil && run.CompletionRefusal != "" {
				source.importResultGap(run.Task, run.Place, run.Role, id, run.CompletionRefusal)
			}
			continue
		}
		if (task.Stopped || stopped[cmp.Or(task.LegacyTask, run.Task)]) && run.State == "open" {
			continue
		}
		if !found {
			switch run.Kind {
			case "retro", "merge":
				role := "retro"
				if run.Kind == "merge" {
					role = "merger"
				}
				task = legacyTaskDefinition{WorkflowTask: dispatch.WorkflowTask{
					ID: "converted-" + importUUID(stage.ID, run.Kind+"/"+run.Task), Role: role, Needs: []string{}, Merges: new(false),
				}, LegacyTask: run.Task, Kind: run.Kind, Place: run.Place}
				definitions[key] = task
				input.Plan.Tasks = append(input.Plan.Tasks, dispatch.TaskImportPlanTask{WorkflowTask: task.WorkflowTask})
				if stopped[run.Task] {
					input.Stopped = append(input.Stopped, task.ID)
				}
			default:
				continue
			}
		}
		attempt := dispatch.TaskImportAttempt{
			ID: id, Task: task.ID, TeamRun: team, StartedAt: run.StartedAt,
			PlanVersion: run.PlanVersion, Type: run.Record.Type, Model: run.Record.Model,
			LegacyTask: run.Task, LegacyPlace: run.Place,
		}
		if _, err := uuid.Parse(attempt.ID); err != nil {
			return dispatch.TaskWorkflowImport{}, fmt.Errorf("the retained run of %s has invalid identity %q: %w", issue, attempt.ID, err)
		}
		if run.Kind == "step" && run.Role != string(claim.RoleArchitect) {
			attempt.Role = run.Role
		}
		if previous, found := latest[task.ID]; found && !historical {
			attempt.Previous = input.Attempts[previous].ID
		}
		if serves || waits {
			if other := owned[task.ID]; other != "" && other != id {
				return dispatch.TaskWorkflowImport{}, fmt.Errorf("%w: selected task %s of %s owns runs %s and %s", store.ErrRetainedTaskInput, task.ID, issue, other, id)
			}
			owned[task.ID] = id
		}
		if owner := owned[task.ID]; !historical && (owner == "" || owner == id) {
			if previous, found := current[task.ID]; found {
				input.Attempts[previous].Current = false
			}
			attempt.Current = true
			current[task.ID] = len(input.Attempts)
		}
		if !historical && (run.PublishedCompletion || run.QueuedCompletion) && run.Kind == "step" &&
			(!task.matchesStepRole(run) || run.BlockID != "" && selectedWork(run.Task, run.BlockID) == "") {
			run.Record.Result = ""
			run.CompletionRefusal = "selected-step-identity"
		}
		attempt.Launches = source.launches(attempt.ID, issue, task, run, bindings, binding)
		attempt.Report, attempt.Decision = legacyResult(issue, attempt, run)
		if attempt.Report == nil && attempt.Current && run.Generation == stage.Generation {
			source.keepEndedWorkHandoff(issue, run, task, &attempt, bindings)
		}
		if run.ReturnedCompletion && attempt.Decision == "pass" {
			attempt.Decision = string(report.TaskStale)
		}
		if historical && (attempt.Report == nil || attempt.Report.Session != run.Record.Session) {
			continue
		}
		if attempt.Report == nil && run.State == "open" {
			attempt.Report, attempt.Decision = source.partialGroupReport(issue, run, attempt)
			if attempt.Report == nil && attempt.Current && run.Generation == stage.Generation {
				source.keepApprovedReview(issue, task, run, &attempt)
			}
		}
		if run.Wait != nil && run.Wait.EndedAt == nil && serves {
			input.Waits = append(input.Waits, dispatch.TaskImportWait{
				ID: run.Wait.ID, Attempt: attempt.ID, Session: run.Wait.Session, WakeAt: run.Wait.WakeAt, WaitingOn: run.Wait.WaitingOn,
			})
		}
		if !historical {
			latest[task.ID] = len(input.Attempts)
		}
		input.Attempts = append(input.Attempts, attempt)
		converted = append(converted, importedTaskRun{run: run, task: task, historical: historical})
	}
	completed := make(map[string]bool)
	for _, task := range source.Tasks {
		if task.Generation == generation && task.EndedUnmerged && task.State == "done" && task.PassedHead == "" {
			completed[task.Task] = true
		}
	}
	for _, task := range all {
		if _, hasAttempt := latest[task.ID]; task.Generation == generation && completed[task.LegacyTask] && !hasAttempt {
			input.CompletedWithoutCommit = append(input.CompletedWithoutCommit, task.ID)
		}
	}
	for i, row := range converted {
		attempt := &input.Attempts[i]
		if attempt.Current && attempt.Report == nil && row.run.Generation == stage.Generation && row.run.CompletionRefusal == "" {
			source.keepCompletedPlanner(issue, plan.Version, row, attempt, bindings)
		}
		stoppedTask := row.task.Stopped || stopped[row.task.LegacyTask]
		if attempt.Decision == "pass" && (stoppedTask && !source.acceptedBeforeStop(generation, row, *attempt) ||
			slices.ContainsFunc(source.Tasks, func(task store.LegacyTaskState) bool {
				return task.Generation == generation && task.Task == row.task.LegacyTask &&
					task.State == "passed" && task.StepWait == "verifying"
			})) {
			attempt.Decision = string(report.TaskStale)
		}
		if _, current := current[row.task.ID]; row.historical && row.run.Kind == "retro" && !current &&
			!stopped[row.run.Task] &&
			!slices.Contains(input.CompletedWithoutCommit, row.task.ID) {
			input.CompletedWithoutCommit = append(input.CompletedWithoutCommit, row.task.ID)
		}
		if row.run.Kind == "merge" && row.run.State == "open" && input.Attempts[i].Current {
			for p := range input.Plan.Tasks {
				task := &input.Plan.Tasks[p]
				if task.ID == row.task.ID {
					task.Repository, task.PullRequest = row.run.PRRepo, row.run.PRNumber
					break
				}
			}
		}
		if row.run.Kind == "merge" && attempt.Report != nil && attempt.Report.PullRequest != nil {
			if merge := source.originalMerge(row.run); merge != nil {
				attempt.Report.PullRequest.MergeCommit = merge.MergeSHA
			}
		}
	}
	source.selectEarlierImportResults(converted, input.Attempts, source.latestTaskWork(stage.Generation, selectedWork))
	for i, row := range converted {
		if !row.historical {
			input.Attempts[i].Inputs = source.inputs(i, row, converted, input.Attempts)
		}
	}
	for changed := true; changed; {
		changed = false
		for i, row := range converted {
			attempt := &input.Attempts[i]
			if !row.historical && (row.run.PublishedCompletion || row.run.QueuedCompletion) && attempt.Decision == "pass" &&
				!hasAllImportedInputs(row.task, attempt.Inputs, input.Attempts, input.CompletedWithoutCommit) {
				attempt.Decision = string(report.TaskStale)
				changed = true
			}
		}
	}
	if readSteps != nil {
		if err := source.stopDeliveredResultGaps(issue, generation, all, &input, converted); err != nil {
			return dispatch.TaskWorkflowImport{}, err
		}
	}
	for i, row := range converted {
		attempt := &input.Attempts[i]
		if source.importResultGap != nil && attempt.Current && row.run.State == "ended" {
			switch {
			case attempt.Report == nil:
				source.importResultGap(row.run.Task, row.run.Place, row.run.Role, attempt.ID, cmp.Or(row.run.CompletionRefusal, "no-exact-terminal-report"))
			case attempt.Decision == string(report.TaskStale):
				source.importResultGap(row.run.Task, row.run.Place, row.run.Role, attempt.ID, "pass-not-standing")
			case attempt.Decision == string(report.TaskWaiting) && row.run.CountedWorkStep() && attempt.Report.Verdict == "":
				source.importResultGap(row.run.Task, row.run.Place, row.run.Role, attempt.ID, "handoff-without-terminal-result")
			}
		}
	}
	if len(input.Plan.Tasks) == 0 {
		input.Plan = nil
	}
	return input, nil
}

// acceptedBeforeStop keeps the selected result that an exact release can retain when the task reopens.
// A submitted report, a report on a replaced head, or a stop of the producing step supplies no result.
func (s legacyTaskWorkflow) acceptedBeforeStop(generation int64, row importedTaskRun, attempt dispatch.TaskImportAttempt) bool {
	run, receipt := row.run, attempt.Report
	if row.historical || !attempt.Current || run.Generation != generation || !run.CountedWorkStep() ||
		(!run.PublishedCompletion && !run.QueuedCompletion) || run.ReturnedCompletion || receipt == nil ||
		receipt.HandoffID == "" || receipt.ReturnTo != nil || receipt.PullRequest == nil ||
		!commitid.Valid(receipt.Commit) || commitid.Zero(receipt.Commit) ||
		slices.ContainsFunc(attempt.Launches, func(l dispatch.TaskImportLaunch) bool { return !l.Retired }) {
		return false
	}
	task := slices.IndexFunc(s.Tasks, func(task store.LegacyTaskState) bool {
		return task.Generation == generation && task.MatchesWorkBlock(run.Task, run.BlockID) &&
			task.State == "stopped" && task.PastStep(run.Place) && task.PassedHead == receipt.Commit
	})
	if task < 0 {
		return false
	}
	pull := receipt.PullRequest
	matches := 0
	for _, p := range s.PullRequests {
		if p.Generation != generation || p.Number != pull.Number || !strings.EqualFold(p.Repo, pull.Repository) {
			continue
		}
		if p.Branch != cmp.Or(s.Tasks[task].Branch, claim.IssueBranch(receipt.Issue)) || p.HeadSHA != receipt.Commit ||
			(p.State != "open" && p.State != "merged") {
			return false
		}
		matches++
	}
	return matches == 1
}

func (s legacyTaskWorkflow) latestTaskWork(generation int64, selected func(task, block string) string) map[string]int64 {
	latest := make(map[string]int64)
	remember := func(task, block string, workGeneration int64) {
		if id := selected(task, block); id != "" {
			latest[id] = max(latest[id], workGeneration)
		}
	}
	for _, task := range s.Tasks {
		if task.Generation < generation && task.PassedHead != "" && task.MatchesWorkBlock(task.Task, task.BlockID) {
			remember(task.Task, task.BlockID, task.Generation)
		}
	}
	for _, run := range s.Runs {
		earlierResult := run.Generation < generation && run.CountedWorkStep() &&
			(run.Record.Result == "passed" || run.Record.Result == "failed" || run.AmbiguousCompletion)
		if run.FailedWork || earlierResult && s.HasOriginalWorkBlock(run) {
			remember(run.Task, run.BlockID, run.Generation)
		}
	}
	return latest
}

func (s legacyTaskWorkflow) selectEarlierImportResults(runs []importedTaskRun, attempts []dispatch.TaskImportAttempt, generations map[string]int64) {
	results := make(map[string]int)
	for i, attempt := range attempts {
		if attempt.Current && attempt.Report != nil {
			results[attempt.Task] = -1
			continue
		}
		if !runs[i].historical || !runs[i].run.CountedWorkStep() || runs[i].run.Generation != generations[attempt.Task] || attempt.Current || attempt.Decision != "pass" ||
			attempt.Report == nil || attempt.Report.HandoffID == "" || attempt.Report.PullRequest == nil {
			continue
		}
		run := runs[i].run
		if !slices.ContainsFunc(s.Tasks, func(task store.LegacyTaskState) bool {
			return task.Generation == run.Generation && task.MatchesWorkBlock(run.Task, run.BlockID) &&
				task.State == "done" && task.PassedHead == attempt.Report.Commit
		}) {
			continue
		}
		if _, seen := results[attempt.Task]; seen {
			results[attempt.Task] = -1
		} else {
			results[attempt.Task] = i
		}
	}
	for _, i := range results {
		if i >= 0 {
			attempts[i].Result = true
		}
	}
}

func hasEarlierWorkReport(run store.LegacyTaskRun) bool {
	if !run.CountedWorkStep() || run.State != "closed" && run.State != "ended" ||
		run.Record.Result != "passed" && run.Record.Result != "failed" ||
		run.Record.Session == "" || run.PRRepo == "" || run.PRNumber <= 0 {
		return false
	}
	if run.Record.ReturnTo != nil && (run.Record.Result != "failed" ||
		run.Role != string(claim.RoleImplementer) || *run.Record.ReturnTo != run.Place) {
		return false
	}
	head := cmp.Or(run.EndCommit, run.Record.EndCommit)
	if !commitid.Valid(head) || run.Record.EndCommit != "" && run.Record.EndCommit != head {
		return false
	}
	handoff, err := uuid.Parse(run.Record.Report)
	return err == nil && handoff != uuid.Nil
}

func hasEarlierRetroReport(run store.LegacyTaskRun) bool {
	head := cmp.Or(run.EndCommit, run.Record.EndCommit)
	return run.Kind == "retro" && run.Counted() && (run.State == "ended" || run.State == "closed") &&
		run.Record.Result == "passed" && run.Record.Session != "" && run.Record.ReturnTo == nil &&
		commitid.Valid(head) && !commitid.Zero(head)
}

func (step legacyTaskDefinition) matchesStepRole(run store.LegacyTaskRun) bool {
	role := step.Role
	if step.Agent == "owner" && run.Role == string(claim.RoleArchitect) {
		if run.CompletionRole != "" && run.CompletionRole != role {
			return false
		}
		role = run.Role
	}
	return run.Role == role && (step.Type == "" || run.Record.Type == "" || run.Record.Type == step.Type)
}

func hasAllImportedInputs(task legacyTaskDefinition, inputs []dispatch.WorkflowInput, attempts []dispatch.TaskImportAttempt,
	completed []string,
) bool {
	for _, required := range slices.Concat(task.Needs, task.Attests) {
		if !slices.Contains(task.Attests, required) && slices.Contains(completed, required) {
			continue
		}
		if !slices.ContainsFunc(inputs, func(input dispatch.WorkflowInput) bool {
			a := findImportAttempt(attempts, input.Attempt)
			return a != nil && a.Task == required && a.Decision == "pass" && (a.Current || a.Result)
		}) {
			return false
		}
	}
	return true
}

type legacyTaskPlace struct {
	Task  string
	Kind  string
	Place int
}

func importUUID(id, part string) string {
	return uuid.NewSHA1(uuid.MustParse(id), []byte(part)).String()
}

func (s legacyTaskWorkflow) inputs(index int, row importedTaskRun, converted []importedTaskRun, attempts []dispatch.TaskImportAttempt) []dispatch.WorkflowInput {
	var inputs []dispatch.WorkflowInput
	refs := slices.Concat(row.task.Needs, row.task.Attests)
	for _, id := range refs {
		if slices.ContainsFunc(inputs, func(input dispatch.WorkflowInput) bool {
			return findImportAttempt(attempts, input.Attempt).Task == id
		}) {
			continue
		}
		attests := slices.Contains(row.task.Attests, id)
		best := -1
		positional := row.run.PublishedCompletion || row.run.QueuedCompletion
		if positional && slices.ContainsFunc(converted, func(other importedTaskRun) bool {
			at := cmp.Or(other.run.StartedAt, other.run.EnteredAt)
			return other.task.ID == id && !other.historical && at != nil && at.After(*row.run.StartedAt)
		}) {
			continue
		}
		for j, candidate := range converted {
			if j == index || candidate.historical && !attempts[j].Result || candidate.task.ID != id ||
				candidate.run.Record.Result != "passed" || !runPreceded(candidate.run, row.run) {
				continue
			}
			if positional && (attempts[j].Report == nil ||
				candidate.run.Record.EndedAt != nil && candidate.run.Record.EndedAt.After(*row.run.StartedAt)) {
				continue
			}
			if attests {
				var matches bool
				if positional {
					matches = s.hasAcceptedAttestationInput(attempts[index].ID, row, candidate.run)
				} else {
					matches = s.hasAttestationInput(row.run, candidate.run)
				}
				if !matches {
					continue
				}
			}
			if best < 0 || runPreceded(converted[best].run, candidate.run) {
				best = j
			}
		}
		if best >= 0 {
			inputs = append(inputs, dispatch.WorkflowInput{Attempt: attempts[best].ID, Attests: attests})
		}
	}
	return inputs
}

// runPreceded reports whether earlier started no later than later did. A run of a step the release
// before ran before it counted starts kept no start, only the moment its phase row completed and the
// moment that row's entry was raised: it precedes a run that started after it
// completed, and a run that entered after another completed follows that one.
func runPreceded(earlier, later store.LegacyTaskRun) bool {
	at, start := cmp.Or(earlier.StartedAt, earlier.Record.EndedAt), cmp.Or(later.StartedAt, later.EnteredAt)
	return at != nil && start != nil && !at.After(*start)
}

func (s legacyTaskWorkflow) hasAttestationInput(check, input store.LegacyTaskRun) bool {
	for _, a := range s.Attestations {
		if a.Generation == check.Generation && a.Task == input.Task && a.Attester == check.Task && a.Position == check.Place && a.Entry == check.Entry {
			return a.SourceHead != "" && a.SourceHead == cmp.Or(input.EndCommit, input.Record.EndCommit)
		}
	}
	return check.StartCommit != "" && check.StartCommit == cmp.Or(input.EndCommit, input.Record.EndCommit)
}

func (s legacyTaskWorkflow) hasAcceptedAttestationInput(checkID string, row importedTaskRun, input store.LegacyTaskRun) bool {
	check := row.run
	evidence := -1
	for i, a := range s.Attestations {
		if a.Generation == check.Generation && a.Task == input.Task && a.Attester == check.Task &&
			a.Position == check.Place && a.Entry == check.Entry && (a.Step == "" || a.Step == checkID) &&
			(a.TaskBlock == "" || a.TaskBlock == input.BlockID) && (a.CheckBlock == "" || a.CheckBlock == check.BlockID) {
			if evidence >= 0 || a.Verdict != "pass" {
				return false
			}
			evidence = i
		}
	}
	// A positional check may have read a newer head than its own implementation left.
	// Only the exact accepted check of an earlier place in that same task gets this edge.
	if input.Task == check.Task && input.BlockID == check.BlockID && input.Generation == check.Generation && input.Place < check.Place {
		return slices.ContainsFunc(s.Tasks, func(task store.LegacyTaskState) bool {
			return task.Generation == check.Generation && task.Task == check.Task && task.BlockID == check.BlockID &&
				task.CompletedStepPosition(check.Place)
		}) || s.hasAttestationInput(check, input)
	}
	if evidence < 0 {
		if row.task.Role != "acceptance" && row.task.Agent != "owner" {
			return false
		}
		return slices.ContainsFunc(s.Tasks, func(task store.LegacyTaskState) bool {
			return task.Generation == input.Generation && task.Task == input.Task && task.BlockID == input.BlockID &&
				(task.State == "done" || task.State == "passed" && task.StepWait != "verifying")
		})
	}
	source := s.Attestations[evidence].SourceHead
	return source != "" && slices.ContainsFunc(s.Tasks, func(task store.LegacyTaskState) bool {
		return task.Generation == input.Generation && task.Task == input.Task && task.BlockID == input.BlockID && task.PassedHead == source
	})
}

// reviewEntryHead returns the head an uncounted review entered on, when one open pull request
// of the issue's repository and review branch had already reached that head.
func (s legacyTaskWorkflow) reviewEntryHead(issue string, check store.LegacyTaskRun) string {
	repository := cmp.Or(s.Issue.GitHubRepo, s.Issue.Repo)
	if repository == "" || check.StartedAt == nil ||
		check.PRRepo != "" && !strings.EqualFold(check.PRRepo, repository) {
		return ""
	}
	branch := cmp.Or(check.Branch, claim.IssueBranch(issue))
	var open *legacyPullRequest
	for i, pull := range s.PullRequests {
		if pull.State != "open" || pull.Branch != branch || !strings.EqualFold(pull.Repo, repository) ||
			check.PRNumber != 0 && pull.Number != check.PRNumber {
			continue
		}
		if open != nil {
			return ""
		}
		open = &s.PullRequests[i]
	}
	if open == nil || !commitid.Valid(open.HeadSHA) || open.HeadUpdatedAt == nil ||
		open.HeadUpdatedAt.After(*check.StartedAt) {
		return ""
	}
	return open.HeadSHA
}

func (s legacyTaskWorkflow) placement(issue string, task legacyTaskDefinition, run store.LegacyTaskRun) *report.Placement {
	place := &report.Placement{Workspace: "issue", PlaceKey: run.Branch,
		Repository: cmp.Or(run.PRRepo, s.Issue.GitHubRepo, s.Issue.Repo), Revision: run.StartCommit, PullRequest: run.PRNumber}
	if run.Branch != "" && run.Branch != claim.IssueBranch(issue) {
		place.Workspace = "worktree"
	}
	if place.PlaceKey == "" {
		// The release before kept no branch of a task's own: a run with none worked its issue's own copy,
		// on the issue's branch. That branch is the key Dispatch holds an imported issue launch to
		// (workflowstore.TaskWorkflow.validateContinuingLaunch), and the key issueOwnPlace reads as the
		// issue's copy when the run's session comes back.
		place.PlaceKey = claim.IssueBranch(issue)
	}
	return place
}

func (s legacyTaskWorkflow) launches(id, issue string, task legacyTaskDefinition, run store.LegacyTaskRun, bindings []store.LegacyTaskBinding, serving store.LegacyTaskBinding) []dispatch.TaskImportLaunch {
	place := s.placement(issue, task, run)
	var launches []dispatch.TaskImportLaunch
	for _, b := range bindings {
		if b.Run == id && b.Given && b.Claim == run.Claim && b.ID != serving.ID {
			launches = append(launches, dispatch.TaskImportLaunch{BindingID: b.ID, WorkflowLaunch: dispatch.WorkflowLaunch{
				Number: b.Number, Session: b.Session, Retired: true, Agent: run.Claim, Placement: place,
			}})
		}
	}
	if serving.Run != "" {
		bindingID := serving.ID
		if bindingID == "" {
			bindingID = importUUID(id, fmt.Sprintf("launch/%d", serving.Number))
		}
		launches = append(launches, dispatch.TaskImportLaunch{BindingID: bindingID, WorkflowLaunch: dispatch.WorkflowLaunch{
			Number: serving.Number, Session: serving.Session, Agent: run.Claim, Placement: place,
		}})
	}
	if len(launches) == 0 && (run.Record.Result == "passed" || run.Record.Result == "failed") {
		launches = append(launches, dispatch.TaskImportLaunch{BindingID: importUUID(id, "legacy report"), WorkflowLaunch: dispatch.WorkflowLaunch{
			Number: 1, Session: run.Record.Session, Retired: true, Agent: run.Claim, Placement: place,
		}})
	}
	return launches
}

// walkedStepResults restores the pass of an ended run whose start was counted but whose result
// was sent to Dispatch alone. WithFinishedUncountedSteps handles steps with no counted run.
func (s legacyTaskWorkflow) walkedStepResults(generation int64, steps []legacyTaskDefinition) []store.LegacyTaskRun {
	runs := slices.Clone(s.Runs)
	for _, task := range s.Tasks {
		if task.Generation != generation {
			continue
		}
		for _, step := range steps {
			place := step.Place
			if step.Generation != generation || step.LegacyTask != task.Task || step.Stopped || !task.PastStep(place) {
				continue
			}
			latest := -1
			for j, run := range runs {
				if run.Kind == "step" && run.Generation == generation && run.Task == task.Task && run.Place == place &&
					(latest < 0 || run.Starts > runs[latest].Starts) {
					latest = j
				}
			}
			if latest < 0 {
				continue
			}
			run := &runs[latest]
			if run.State != "ended" || run.Record.Result != "" || run.StartedAt == nil || run.CompletionRefusal != "" || run.FailedWork {
				continue
			}
			role := step.Role
			if step.Agent == "owner" {
				role = string(claim.RoleArchitect)
			}
			if run.Role != role {
				continue
			}
			row, found := s.FinishedPhase(task.Task, place, role)
			if run.CountedWorkStep() && run.Record.Report != "" && row.Verdict == "" {
				continue
			}
			if found && row.Claim == run.Claim && commitid.Valid(row.Commit) && !commitid.Zero(row.Commit) &&
				!row.CompletedAt.Before(*run.StartedAt) && (run.EndCommit == "" || row.Commit == run.EndCommit) &&
				(row.Entry == 0 || run.Entry == 0 || row.Entry == run.Entry) &&
				(run.Record.Session == "" || row.Session == run.Record.Session) &&
				(run.Record.Report == "" || row.Handoff == run.Record.Report) {
				passWalkedStep(run, row)
			}
		}
	}
	return runs
}

// passWalkedStep gives run the pass its step's completed phase row kept: the handoff commit it ended
// at, and the session and the handoff record the row names where the run names none.
func passWalkedStep(run *store.LegacyTaskRun, row store.LegacyTaskPhaseReport) {
	run.Record.Result, run.Record.EndCommit, run.Record.EndedAt = "passed", row.Commit, row.CompletedAt
	run.Record.Session = cmp.Or(run.Record.Session, row.Session)
	if handoff, err := uuid.Parse(row.Handoff); err == nil && handoff != uuid.Nil && run.Record.Report == "" {
		run.Record.Report = handoff.String()
	}
}

func (s legacyTaskWorkflow) originalMerge(run store.LegacyTaskRun) *legacyPullRequest {
	for i := range s.PullRequests {
		pull := &s.PullRequests[i]
		if pull.Generation == run.Generation && pull.Number == run.PRNumber && strings.EqualFold(pull.Repo, run.PRRepo) &&
			pull.State == "merged" && strings.EqualFold(pull.HeadSHA, run.EndCommit) &&
			commitid.Valid(pull.MergeSHA) && !commitid.Zero(pull.MergeSHA) {
			return pull
		}
	}
	return nil
}

func (s legacyTaskWorkflow) stopDeliveredResultGaps(issue string, generation int64, steps []legacyTaskDefinition, input *dispatch.TaskWorkflowImport, rows []importedTaskRun) error {
	type resultGap struct {
		task, role, run, reason string
		place                   int
	}
	var gaps map[string]resultGap
	var deliveredSteps map[string]bool
	var stale []int
	stop := func(step legacyTaskDefinition, index int, reason string) {
		run := ""
		if index >= 0 {
			attempt := &input.Attempts[index]
			attempt.Current, attempt.Result = false, false
			run = attempt.ID
		}
		if !slices.Contains(input.Stopped, step.ID) {
			input.Stopped = append(input.Stopped, step.ID)
		}
		if gaps == nil {
			gaps = make(map[string]resultGap)
		}
		gaps[step.ID] = resultGap{task: step.LegacyTask, place: step.Place, role: step.Role, run: run, reason: reason}
	}
	refuse := func(step legacyTaskDefinition) error {
		return fmt.Errorf("%w: delivered task %s of %s has conflicting evidence for step %d (%s)",
			store.ErrRetainedTaskInput, step.LegacyTask, issue, step.Place, step.Role)
	}
	for _, task := range s.Tasks {
		if task.Generation != generation || task.State == "stopped" {
			continue
		}
		branch := cmp.Or(task.Branch, claim.IssueBranch(issue))
		repo := cmp.Or(s.Issue.GitHubRepo, s.Issue.Repo)
		merged := s.retainedFinalPull(issue, task) != nil || slices.ContainsFunc(s.PullRequests, func(p legacyPullRequest) bool {
			return p.Generation == generation && p.State == "merged" && p.Branch == branch &&
				strings.EqualFold(p.Repo, repo) && (p.MergedAsOwn || task.PassedHead != "" && strings.EqualFold(p.HeadSHA, task.PassedHead)) &&
				commitid.Valid(p.HeadSHA) && !commitid.Zero(p.HeadSHA) && commitid.Valid(p.MergeSHA) && !commitid.Zero(p.MergeSHA)
		})
		if !merged {
			merged = slices.ContainsFunc(s.Runs, func(run store.LegacyTaskRun) bool {
				if run.Generation != generation || run.Task != task.Task || run.BlockID != task.BlockID ||
					run.Kind != "merge" || run.Record.Result != "passed" {
					return false
				}
				merge := s.originalMerge(run)
				return merge != nil && merge.Branch == branch && strings.EqualFold(merge.Repo, repo)
			})
		}
		if !merged {
			continue
		}
		for _, step := range steps {
			if step.Generation != generation || step.LegacyTask != task.Task || step.Stopped || !task.PastStep(step.Place) {
				continue
			}
			if deliveredSteps == nil {
				deliveredSteps = make(map[string]bool)
			}
			deliveredSteps[step.ID] = true
			i := slices.IndexFunc(input.Attempts, func(a dispatch.TaskImportAttempt) bool {
				return a.Task == step.ID && (a.Current || a.Result)
			})
			if i < 0 {
				stop(step, i, "no-exact-terminal-report")
				continue
			}
			a, run := &input.Attempts[i], rows[i].run
			if a.Report != nil && a.Decision == "pass" {
				continue
			}
			if run.State == "open" || run.ReturnedCompletion {
				return refuse(step)
			}
			if a.Report != nil && a.Decision == string(report.TaskStale) {
				stale = append(stale, i)
				continue
			}
			switch run.CompletionRefusal {
			case "", store.LegacyImportStoppedStep:
				if a.Decision == "" || a.Decision == string(report.TaskWaiting) && run.CountedWorkStep() {
					stop(step, i, cmp.Or(run.CompletionRefusal, "no-exact-terminal-report"))
					continue
				}
			}
			return refuse(step)
		}
	}
	missing := func(id string) bool { _, found := gaps[id]; return found }
	for len(stale) > 0 {
		before := len(stale)
		stale = slices.DeleteFunc(stale, func(i int) bool {
			step := rows[i].task
			if !slices.ContainsFunc(step.Needs, missing) && !slices.ContainsFunc(step.Attests, missing) {
				return false
			}
			stop(step, i, "pass-not-standing")
			return true
		})
		if len(stale) == before {
			return refuse(rows[stale[0]].task)
		}
	}
	if len(gaps) == 0 {
		return nil
	}
	for _, step := range steps {
		if step.Generation != generation || deliveredSteps[step.ID] || slices.Contains(input.Stopped, step.ID) ||
			slices.Contains(input.CompletedWithoutCommit, step.ID) {
			continue
		}
		for _, required := range [2][]string{step.Needs, step.Attests} {
			if i := slices.IndexFunc(required, missing); i >= 0 {
				return fmt.Errorf("%w: undelivered task %s needs historical step %s with no standing result in %s",
					store.ErrRetainedTaskInput, step.ID, required[i], issue)
			}
		}
	}
	if s.importResultGap != nil {
		for _, id := range input.Stopped {
			if gap, found := gaps[id]; found {
				s.importResultGap(gap.task, gap.place, gap.role, gap.run, gap.reason)
			}
		}
	}
	return nil
}

func (s legacyTaskWorkflow) retainedFinalPull(issue string, task store.LegacyTaskState) *legacyPullRequest {
	if task.State != "done" || task.EndedUnmerged {
		return nil
	}
	branch := cmp.Or(task.Branch, claim.IssueBranch(issue))
	if slices.ContainsFunc(s.Tasks, func(other store.LegacyTaskState) bool {
		return other.Generation == task.Generation && other.Task != task.Task &&
			cmp.Or(other.Branch, claim.IssueBranch(issue)) == branch
	}) {
		return nil
	}
	var pull *legacyPullRequest
	for i := range s.PullRequests {
		p := &s.PullRequests[i]
		if p.Generation != task.Generation || p.Branch != branch || p.State != "merged" || !p.MergedAsOwn {
			continue
		}
		if pull != nil || p.Repo == "" || p.Number <= 0 ||
			!commitid.Valid(p.HeadSHA) || commitid.Zero(p.HeadSHA) ||
			!commitid.Valid(p.MergeSHA) || commitid.Zero(p.MergeSHA) {
			return nil
		}
		pull = p
	}
	return pull
}

func stoppedImportGap(slot dispatch.WorkflowTaskSlot) bool {
	return slot.Key != "" && slot.ReleaseID != "" && slot.ClosedAt != nil && slot.Attempt == "" &&
		slot.TeamRun == "" && !slot.ReleaseRequired && !slot.Ready && !slot.LaunchReady && !slot.Cancelled && slot.Child == nil
}

func (w *workflowRuntime) settleImportedGapsForClose(ctx context.Context, snapshot dispatch.WorkflowSnapshot, facts *taskgraph.Issue) error {
	if !facts.Runnable || !facts.Selected || snapshot.Plan == nil ||
		!slices.ContainsFunc(snapshot.Tasks, stoppedImportGap) ||
		!slices.ContainsFunc(snapshot.PullRequests, func(p dispatch.WorkflowPull) bool { return p.Protected }) {
		return nil
	}
	plan := snapshot.Plan
	basis, err := store.ReadImportedTaskCloseBasis(ctx, w.pool, snapshot.Issue, plan.ID, plan.Generation, plan.Version)
	if err != nil || len(basis.StoppedReleases) == 0 {
		return err
	}
	var steps []legacyTaskDefinition
	if err := json.Unmarshal(basis.Tasks, &steps); err != nil {
		return err
	}
	var source legacyTaskWorkflow
	if err := json.Unmarshal(basis.Legacy, &source); err != nil {
		return err
	}
	i := -1
	for _, task := range plan.Tasks {
		if task.Role == "retro" {
			continue
		}
		i++
		if facts.SelectedWork[i].Finished || facts.SelectedWork[i].Cancelled || task.ChildIssue != "" {
			continue
		}
		key := importedTaskKey(task)
		if !slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.ID == task.ID && slot.Key == key && slot.Role == task.Role &&
				stoppedImportGap(slot) && basis.StoppedReleases[key] == slot.ReleaseID
		}) {
			continue
		}
		n := slices.IndexFunc(steps, func(step legacyTaskDefinition) bool {
			return step.Generation == plan.Generation && step.ID == task.ID &&
				step.BlockID == task.BlockID && step.Role == task.Role && !step.Stopped
		})
		if n < 0 {
			continue
		}
		step := steps[n]
		original := slices.IndexFunc(steps, func(base legacyTaskDefinition) bool {
			return base.Generation == plan.Generation && base.ID == step.LegacyTask && base.LegacyTask == step.LegacyTask
		})
		if original < 0 {
			continue
		}
		previous := slices.IndexFunc(source.Tasks, func(old store.LegacyTaskState) bool {
			return old.Generation == plan.Generation && old.Task == step.LegacyTask && old.BlockID == steps[original].BlockID &&
				old.PastStep(step.Place)
		})
		if previous < 0 || slices.ContainsFunc(snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool {
			return a.TaskKey == key && a.Current
		}) {
			continue
		}
		old := source.retainedFinalPull(snapshot.Issue, source.Tasks[previous])
		if old == nil {
			continue
		}
		if n == original && !slices.ContainsFunc(source.Finalizations, func(final legacyTaskFinalization) bool {
			return (final.Task == step.LegacyTask || final.Task == "" && step.LegacyTask == stepplan.DefaultTask) &&
				strings.EqualFold(final.Repo, old.Repo) && final.Number == old.Number && final.MergeSHA == old.MergeSHA
		}) {
			continue
		}
		if slices.ContainsFunc(snapshot.PullRequests, func(p dispatch.WorkflowPull) bool {
			return p.Protected && p.State == "merged" && p.RepositoryID > 0 && p.PullID > 0 && p.Number == old.Number &&
				strings.EqualFold(p.Repository, old.Repo) && p.Head == old.HeadSHA && p.Merge == old.MergeSHA
		}) {
			facts.SelectedWork[i].Finished = true
		}
	}
	return nil
}

func (s legacyTaskWorkflow) partialGroupReport(issue string, run store.LegacyTaskRun, attempt dispatch.TaskImportAttempt) (*report.Receipt, string) {
	if run.Kind != "step" || run.StartedAt == nil {
		return nil, ""
	}
	inGroup := slices.IndexFunc(s.Tasks, func(task store.LegacyTaskState) bool {
		return task.Generation == run.Generation && task.Task == run.Task && slices.Contains(task.JoinReported, run.Place)
	})
	if inGroup < 0 {
		return nil, ""
	}
	for _, p := range s.Phases {
		if p.Task != run.Task || p.Place != run.Place || p.Claim != run.Claim || p.CompletedAt == nil ||
			p.CompletedAt.Before(*run.StartedAt) || p.Handoff == "" {
			continue
		}
		for _, launch := range attempt.Launches {
			if launch.Session != p.Session || p.Session == "" {
				continue
			}
			receipt := &report.Receipt{
				ID: importUUID(attempt.ID, "settled report"), Issue: issue, Run: attempt.ID, Launch: launch.Number,
				Session: p.Session, HandoffID: p.Handoff, HandoffVersion: p.Version, Status: report.Applied,
				Facts: report.Facts{Summary: p.Summary, Body: p.Body, Verdict: p.Verdict, Commit: p.Commit},
			}
			decision := ""
			if p.Verdict == "fail" && s.Tasks[inGroup].JoinReturnTo > 0 {
				receipt.ReturnTo = new(s.Tasks[inGroup].JoinReturnTo)
			} else if p.Verdict == "" {
				decision = "waiting"
			}
			return receipt, decision
		}
	}
	return nil, ""
}

func (s legacyTaskWorkflow) keepCompletedPlanner(issue string, version *int, row importedTaskRun, attempt *dispatch.TaskImportAttempt, bindings []store.LegacyTaskBinding) {
	run, task := row.run, row.task
	if run.Kind != "step" || run.State != "ended" || run.Role != string(claim.RolePlanner) ||
		task.Role != run.Role || task.Generation != run.Generation || version == nil ||
		run.PlanVersion == nil || *version <= 0 ||
		run.Task == "" || run.Place <= 0 || run.Claim == "" || run.Entry <= 0 ||
		run.StartedAt == nil || run.StartedAt.IsZero() || run.EndCommit != "" ||
		run.Record.EndCommit != "" || run.Record.Result != "" || run.Record.ReturnTo != nil {
		return
	}
	var handoff *store.LegacyTaskPhaseReport
	for i := range s.Phases {
		p := &s.Phases[i]
		if p.Task != run.Task || p.Place != run.Place || p.Role != run.Role || p.Claim != run.Claim ||
			(p.Entry != 0 && p.Entry != run.Entry) || p.CompletedAt == nil || p.CompletedAt.Before(*run.StartedAt) {
			continue
		}
		if handoff != nil {
			return
		}
		handoff = p
	}
	if handoff == nil || handoff.Version <= 0 || handoff.Commit != "" || handoff.Verdict != "" ||
		handoff.Session == "" || strings.TrimSpace(handoff.Summary) == "" || report.ValidateBody(handoff.Body) != nil ||
		run.Record.Session != "" && run.Record.Session != handoff.Session ||
		run.Record.Report != "" && run.Record.Report != handoff.Handoff {
		return
	}
	if *run.PlanVersion != *version && !s.plannerSelectedOwnerPlan(run, *version, *handoff.CompletedAt) {
		return
	}
	handoffID, err := uuid.Parse(handoff.Handoff)
	if err != nil || handoffID == uuid.Nil {
		return
	}
	if slices.ContainsFunc(s.Runs, func(other store.LegacyTaskRun) bool {
		if other.Starts <= 0 || other.Generation != run.Generation || other.Task != run.Task ||
			other.Kind != run.Kind || other.Place != run.Place || other.ID(issue) == attempt.ID {
			return false
		}
		if other.Starts >= run.Starts {
			return true
		}
		return other.Role == run.Role && other.Claim == run.Claim &&
			(other.StartedAt == nil || !other.StartedAt.After(*handoff.CompletedAt)) &&
			(handoff.Entry == 0 || other.Entry == handoff.Entry)
	}) {
		return
	}
	var launch uint64
	for _, held := range attempt.Launches {
		if held.Session != handoff.Session || !held.Retired {
			continue
		}
		if launch != 0 {
			return
		}
		launch = held.Number
	}
	for _, b := range bindings {
		if b.Run == attempt.ID && (launch == 0 || b.Number > launch) {
			return
		}
	}
	if launch == 0 {
		if len(attempt.Launches) != 0 {
			return
		}
		launch = 1
		attempt.Launches = append(attempt.Launches, dispatch.TaskImportLaunch{
			BindingID: importUUID(attempt.ID, "legacy report"),
			WorkflowLaunch: dispatch.WorkflowLaunch{
				Number: launch, Session: handoff.Session, Retired: true, Agent: run.Claim, Placement: s.placement(issue, task, run),
			},
		})
	}
	attempt.Report = &report.Receipt{
		ID: importUUID(attempt.ID, "settled report"), Issue: issue, Run: attempt.ID, Launch: launch,
		Session: handoff.Session, HandoffID: handoff.Handoff, HandoffVersion: handoff.Version, Status: report.Applied,
		Facts: report.Facts{Summary: handoff.Summary, Body: handoff.Body},
	}
	attempt.Decision = "pass"
}

func (s legacyTaskWorkflow) plannerSelectedOwnerPlan(run store.LegacyTaskRun, selected int, completed time.Time) bool {
	if *run.PlanVersion != 0 {
		return false
	}
	var defaultAtStart, ownerAtHandoff bool
	for _, plan := range s.PlanVersions {
		if plan.Generation != run.Generation {
			continue
		}
		switch plan.Source {
		case "default":
			if plan.Version == 0 && plan.Artifact == "" && !plan.GivenAt.IsZero() && !plan.GivenAt.After(*run.StartedAt) {
				defaultAtStart = true
			}
		case "owner":
			if plan.GivenAt.After(completed) {
				continue
			}
			if ownerAtHandoff || plan.Version != selected || plan.Artifact == "" || !plan.GivenAt.After(*run.StartedAt) {
				return false
			}
			ownerAtHandoff = true
		}
	}
	return defaultAtStart && ownerAtHandoff
}

func (s legacyTaskWorkflow) keepEndedWorkHandoff(issue string, run store.LegacyTaskRun, task legacyTaskDefinition, attempt *dispatch.TaskImportAttempt, bindings []store.LegacyTaskBinding) {
	if !run.CountedWorkStep() || run.State != "ended" && run.State != "closed" || !task.matchesStepRole(run) ||
		run.Record.Result != "" || run.Record.ReturnTo != nil || run.StartedAt == nil ||
		run.FailedWork || run.AmbiguousCompletion || run.CompletionRefusal != "" {
		return
	}
	handoff, err := uuid.Parse(run.Record.Report)
	head := cmp.Or(run.EndCommit, run.Record.EndCommit)
	if err != nil || handoff == uuid.Nil || !commitid.Valid(head) || commitid.Zero(head) ||
		run.Record.EndCommit != "" && run.Record.EndCommit != head {
		return
	}
	var phase *store.LegacyTaskPhaseReport
	for i := range s.Phases {
		p := &s.Phases[i]
		if p.Handoff != run.Record.Report {
			continue
		}
		if phase != nil || p.Task != run.Task || p.Place != run.Place || p.Claim != run.Claim || p.Role != run.Role ||
			p.Entry != 0 && p.Entry != run.Entry || p.CompletedAt == nil || p.CompletedAt.Before(*run.StartedAt) ||
			p.EntryRaisedAt != nil && p.CompletedAt.Before(*p.EntryRaisedAt) ||
			p.Session == "" || run.Record.Session != "" && p.Session != run.Record.Session ||
			p.Commit != head || p.Verdict != "" || p.Version <= 0 {
			return
		}
		phase = p
	}
	session := run.Record.Session
	version := 0
	facts := report.Facts{Commit: head}
	if phase != nil {
		session, version = phase.Session, phase.Version
		facts = phase.ReportFacts(run)
	}
	if session == "" {
		return
	}
	var number uint64
	for _, launch := range attempt.Launches {
		if launch.Session == session && launch.Retired {
			if number != 0 {
				return
			}
			number = launch.Number
		}
	}
	if number == 0 {
		if slices.ContainsFunc(bindings, func(b store.LegacyTaskBinding) bool { return b.Run == attempt.ID && b.Given }) {
			return
		}
		for _, c := range s.Claims {
			entry := c.ServedEntry
			if c.Role != "" && c.Role != run.Role {
				entry = c.RoleEntries[run.Role].Served
			}
			if c.Token == run.Claim && c.Session == session && c.Generation > 0 &&
				c.ServingGeneration == run.Generation && run.Entry > 0 && entry == run.Entry {
				if number != 0 {
					return
				}
				number = c.Generation
			}
		}
		if number == 0 {
			return
		}
		attempt.Launches = append(attempt.Launches, dispatch.TaskImportLaunch{
			BindingID: importUUID(attempt.ID, fmt.Sprintf("launch/%d", number)),
			WorkflowLaunch: dispatch.WorkflowLaunch{
				Number: number, Session: session, Agent: run.Claim, Retired: true, Placement: s.placement(issue, task, run),
			},
		})
	}
	if run.PRRepo != "" && run.PRNumber > 0 {
		facts.PullRequest = &report.ResultPullRequest{Repository: run.PRRepo, Number: run.PRNumber}
	}
	attempt.Report = &report.Receipt{
		ID: importUUID(attempt.ID, "settled report"), Issue: issue, Run: attempt.ID, Launch: number,
		Session: session, HandoffID: handoff.String(), HandoffVersion: version, Status: report.Applied, Facts: facts,
	}
	attempt.Decision = string(report.TaskWaiting)
}

func (s legacyTaskWorkflow) keepApprovedReview(issue string, task legacyTaskDefinition, run store.LegacyTaskRun, attempt *dispatch.TaskImportAttempt) {
	if run.Kind != "step" || run.Role != "reviewer" || run.StartedAt == nil || run.Entry <= 0 ||
		run.PRRepo == "" || run.PRNumber <= 0 || !commitid.Valid(run.StartCommit) ||
		!strings.EqualFold(run.PRRepo, cmp.Or(s.Issue.GitHubRepo, s.Issue.Repo)) {
		return
	}
	for _, p := range s.Phases {
		if p.Role != run.Role || p.Task != run.Task || p.Place != run.Place || p.Claim != run.Claim ||
			p.CompletedAt == nil || p.CompletedAt.Before(*run.StartedAt) || p.Handoff == "" ||
			p.Version <= 0 || p.Session == "" || p.Body == "" || p.Verdict != "" || p.Commit != run.StartCommit {
			continue
		}
		if p.Entry != run.Entry && (p.Entry != 0 || slices.ContainsFunc(s.Runs, func(other store.LegacyTaskRun) bool {
			return other.Starts > 0 && other.Generation == run.Generation && other.Task == run.Task &&
				other.Kind == run.Kind && other.Place == run.Place && other.ID(issue) != attempt.ID
		})) {
			continue
		}
		d := p.Decision
		if d == nil || d.State != "approved" || d.Refused != "" || d.ReviewID <= 0 || d.Head != p.Commit ||
			d.PullRequest == nil || !strings.EqualFold(d.PullRequest.Repo, run.PRRepo) || d.PullRequest.Number != run.PRNumber {
			return
		}
		if len(attempt.Launches) == 0 {
			attempt.Launches = append(attempt.Launches, dispatch.TaskImportLaunch{
				BindingID: importUUID(attempt.ID, "legacy report"),
				WorkflowLaunch: dispatch.WorkflowLaunch{
					Number: 1, Session: p.Session, Retired: true, Agent: run.Claim, Placement: s.placement(issue, task, run),
				},
			})
		}
		for i := len(attempt.Launches) - 1; i >= 0; i-- {
			launch := attempt.Launches[i]
			if launch.Session == p.Session {
				attempt.LegacyReviewID = d.ReviewID
				attempt.Report = &report.Receipt{
					ID: importUUID(attempt.ID, "settled report"), Issue: issue, Run: attempt.ID, Launch: launch.Number,
					Session: p.Session, HandoffID: p.Handoff, HandoffVersion: p.Version, Status: report.Historical,
					Facts: report.Facts{Summary: p.Summary, Body: p.Body, Verdict: "pass", Commit: p.Commit,
						PullRequest: &report.ResultPullRequest{Repository: run.PRRepo, Number: run.PRNumber}},
				}
				return
			}
		}
		return
	}
}

func legacyResult(issue string, attempt dispatch.TaskImportAttempt, run store.LegacyTaskRun) (*report.Receipt, string) {
	var verdict string
	switch run.Record.Result {
	case "passed":
		verdict = "pass"
	case "failed":
		verdict = "fail"
	default:
		return nil, ""
	}
	if len(attempt.Launches) == 0 {
		return nil, ""
	}
	launch := attempt.Launches[len(attempt.Launches)-1]
	if run.Record.Session != "" {
		for i := len(attempt.Launches) - 1; i >= 0; i-- {
			if attempt.Launches[i].Session == run.Record.Session {
				launch = attempt.Launches[i]
				break
			}
		}
		if launch.Session != run.Record.Session {
			return nil, ""
		}
	}
	receipt := &report.Receipt{
		ID: importUUID(attempt.ID, "settled report"), Issue: issue, Run: attempt.ID,
		Launch: launch.Number, Session: launch.Session, Status: report.Applied,
		Facts: report.Facts{Verdict: verdict, Commit: cmp.Or(run.EndCommit, run.Record.EndCommit), ReturnTo: run.Record.ReturnTo,
			Rating: run.Record.Rating, RatingReason: run.Record.RatingReason},
	}
	if handoff, err := uuid.Parse(run.Record.Report); err == nil {
		receipt.HandoffID = handoff.String()
	}
	if run.PRRepo != "" && run.PRNumber > 0 {
		receipt.PullRequest = &report.ResultPullRequest{Repository: run.PRRepo, Number: run.PRNumber}
	}
	return receipt, verdict
}

func importedTaskKey(task dispatch.WorkflowTask) string {
	return cmp.Or(task.BlockID, "default/"+task.ID)
}

func findImportAttempt(attempts []dispatch.TaskImportAttempt, id string) *dispatch.TaskImportAttempt {
	for i := range attempts {
		if attempts[i].ID == id {
			return &attempts[i]
		}
	}
	return nil
}

func (s legacyTaskWorkflow) processes(issue string, input dispatch.TaskWorkflowImport) []store.ImportedTaskProcess {
	if input.Plan == nil {
		return nil
	}
	var processes []store.ImportedTaskProcess
	for _, run := range s.Runs {
		if run.State != "open" {
			continue
		}
		attempt := findImportAttempt(input.Attempts, run.ID(issue))
		if attempt == nil || !attempt.Current {
			continue
		}
		i := slices.IndexFunc(input.Plan.Tasks, func(task dispatch.TaskImportPlanTask) bool { return task.ID == attempt.Task })
		if i < 0 {
			continue
		}
		var deliveryID string
		if delivery := s.DeliveryForRun(run); delivery != nil {
			deliveryID = delivery.ID
		}
		for _, launch := range attempt.Launches {
			for _, worker := range s.Claims {
				if worker.Token != run.Claim || worker.Session != launch.Session || worker.Generation != launch.Number || worker.EndedGeneration == worker.Generation || launch.Retired {
					continue
				}
				processes = append(processes, store.ImportedTaskProcess{
					TaskLaunch:      claim.TaskLaunch{Issue: issue, Task: importedTaskKey(input.Plan.Tasks[i].WorkflowTask), Attempt: attempt.ID, Launch: launch.Number},
					TaskLaunchProof: claim.TaskLaunchProof{TeamRun: attempt.TeamRun, BindingID: launch.BindingID},
					Claim:           worker.Token, Session: worker.Session, Generation: worker.Generation, DeliveryID: deliveryID,
				})
			}
		}
	}
	return processes
}

type taskContinuationClient interface {
	ContinueTaskWorkflow(context.Context, string, json.RawMessage) (dispatch.TaskContinuationReceipt, error)
}

func (w *workflowRuntime) continueImportedRun(ctx context.Context, issue string, stage store.TaskWorkflowImportStage) error {
	client, ok := w.dispatch.(taskContinuationClient)
	if !ok {
		return fmt.Errorf("Dispatch cannot continue run %s on %s", stage.PendingRun, issue)
	}
	var source legacyTaskWorkflow
	var imported dispatch.TaskWorkflowImport
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return err
	}
	if err := json.Unmarshal(stage.Payload, &imported); err != nil {
		return err
	}
	if !stage.Imported || imported.ID != stage.ID || imported.Plan == nil || imported.Plan.Generation != stage.Generation {
		return store.ErrTaskWorkflowImportSourceChanged
	}
	if stage.PendingRequest == nil {
		bindings, err := store.ReadLegacyTaskBindings(ctx, w.pool, issue)
		if err != nil {
			return err
		}
		team, err := w.bootStore.TaskTeamRun(ctx, issue)
		if err != nil {
			return err
		}
		input, err := source.continuation(issue, team, stage, imported, bindings)
		if err != nil {
			return err
		}
		body, err := json.Marshal(input)
		if err != nil {
			return err
		}
		stage.PendingRequest, err = store.KeepTaskContinuation(ctx, w.pool, issue, stage, body)
		if err != nil {
			return err
		}
	}
	var next dispatch.TaskImportContinuation
	if err := json.Unmarshal(stage.PendingRequest, &next); err != nil {
		return err
	}
	if next.ID != stage.ID || next.Plan != imported.Plan.ID || next.Attempt.ID != stage.PendingRun || next.Generation != stage.Generation {
		return store.ErrTaskWorkflowImportSourceChanged
	}
	var process *store.ImportedTaskProcess
	if next.Attempt.Report == nil {
		processes := source.processes(issue, dispatch.TaskWorkflowImport{Plan: imported.Plan, Attempts: []dispatch.TaskImportAttempt{next.Attempt}})
		if len(processes) != 1 {
			return fmt.Errorf("%w: run %s of %s has %d matching processes", store.ErrRetainedTaskInput, stage.PendingRun, issue, len(processes))
		}
		process = &processes[0]
	}
	receipt, err := client.ContinueTaskWorkflow(ctx, issue, stage.PendingRequest)
	if err != nil {
		return err
	}
	if receipt.ID != next.ID || receipt.Plan != next.Plan || receipt.Run != next.Attempt.ID {
		return store.ErrTaskWorkflowImportSourceChanged
	}
	body, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	return store.CompleteTaskContinuation(ctx, w.pool, issue, stage, process, body)
}

func (s legacyTaskWorkflow) continuation(issue, team string, stage store.TaskWorkflowImportStage, original dispatch.TaskWorkflowImport, bindings []store.LegacyTaskBinding) (dispatch.TaskImportContinuation, error) {
	var next dispatch.TaskImportContinuation
	normalized, err := s.LegacyTaskSource.WithEndedReports(issue)
	if err != nil {
		return next, err
	}
	s.LegacyTaskSource = normalized
	live, err := s.LiveTaskLaunches(issue, stage.Generation, bindings)
	if err != nil {
		return next, err
	}
	serving, found := live[stage.PendingRun]
	if team == "" || findImportAttempt(original.Attempts, stage.PendingRun) != nil {
		return next, store.ErrRetainedTaskInput
	}
	i := slices.IndexFunc(s.Runs, func(r store.LegacyTaskRun) bool { return r.ID(issue) == stage.PendingRun })
	if i < 0 {
		return next, store.ErrRetainedTaskInput
	}
	run := s.Runs[i]
	id, stopped, err := s.SelectedTaskForRun(issue, stage.Tasks, stage.Generation, run)
	if err != nil {
		return next, err
	}
	j := slices.IndexFunc(original.Plan.Tasks, func(t dispatch.TaskImportPlanTask) bool { return t.ID == id })
	if stopped || j < 0 || run.Kind != "step" || run.Generation != stage.Generation || run.StartedAt == nil {
		return next, store.ErrRetainedTaskInput
	}
	task := original.Plan.Tasks[j].WorkflowTask
	if task.Role != run.Role || task.Type != run.Record.Type {
		return next, store.ErrRetainedTaskInput
	}
	attempt := dispatch.TaskImportAttempt{ID: stage.PendingRun, Task: id, TeamRun: team, Current: true, StartedAt: run.StartedAt,
		LegacyTask: run.Task, LegacyPlace: run.Place, Role: run.Role, Type: task.Type, PlanVersion: run.PlanVersion}
	if run.State == "ended" {
		serving, attempt.Report = s.endedTester(issue, run, bindings)
		if attempt.Report == nil {
			return next, fmt.Errorf("%w: no exact terminal tester report for %s", store.ErrRetainedTaskInput, stage.PendingRun)
		}
	} else if !found || run.Claim != serving.Claim {
		return next, store.ErrRetainedTaskInput
	}
	attempt.Launches = s.launches(attempt.ID, issue, legacyTaskDefinition{WorkflowTask: task}, run, bindings, serving)
	if len(attempt.Launches) != 1 || attempt.Launches[0].Retired {
		return next, store.ErrRetainedTaskInput
	}
	for _, prior := range original.Attempts {
		attests := slices.Contains(task.Attests, prior.Task)
		if prior.Current && (attests || slices.Contains(task.Needs, prior.Task)) {
			attempt.Inputs = append(attempt.Inputs, dispatch.WorkflowInput{Attempt: prior.ID, Attests: attests})
		}
	}
	return dispatch.TaskImportContinuation{ID: stage.ID, Plan: original.Plan.ID, Generation: stage.Generation, Start: run.Starts, Attempt: attempt}, nil
}

func (s legacyTaskWorkflow) endedTester(issue string, run store.LegacyTaskRun, bindings []store.LegacyTaskBinding) (store.LegacyTaskBinding, *report.Receipt) {
	var serving store.LegacyTaskBinding
	if run.StartCommit != run.EndCommit {
		return serving, nil
	}
	for _, b := range bindings {
		if b.Run == run.ID(issue) && b.Given && !b.Retired && b.Session == run.Record.Session && b.Claim == run.Claim {
			serving = b
		}
	}
	if serving.Run == "" {
		for _, c := range s.Claims {
			if c.Token == run.Claim && c.Session == run.Record.Session && c.Generation > 0 {
				serving = store.LegacyTaskBinding{Run: run.ID(issue), Number: c.Generation, Claim: run.Claim, Session: c.Session}
			}
		}
	}
	p := s.ArchivedPhaseReport(issue, run, serving)
	if p == nil {
		return serving, nil
	}
	return serving, &report.Receipt{ID: importUUID(serving.Run, "settled report"), Issue: issue, Run: serving.Run,
		Launch: serving.Number, Session: p.Session, HandoffID: p.Handoff, HandoffVersion: p.Version, Status: report.Applied,
		Facts: p.ReportFacts(run)}
}
