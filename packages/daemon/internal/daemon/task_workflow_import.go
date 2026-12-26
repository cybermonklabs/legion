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
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (w *workflowRuntime) prepareTaskWorkflow(ctx context.Context, issue string) error {
	stage, err := store.ReadTaskWorkflowImport(ctx, w.pool, issue)
	if err != nil || stage.ID == "" {
		return err
	}
	if stage.Imported {
		return w.forwardTaskWorkflowReports(ctx, issue, stage)
	}
	var input dispatch.TaskWorkflowImport
	var source legacyTaskWorkflow
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return fmt.Errorf("decode task import source of %s: %w", issue, err)
	}
	if stage.Payload == nil {
		bindings, err := store.ReadLegacyTaskBindings(ctx, w.pool, issue)
		if err != nil {
			return err
		}
		team, err := store.ReserveImportedTaskTeam(ctx, w.pool, issue)
		if err != nil {
			return err
		}
		input, err = convertTaskWorkflow(issue, stage, team, source, bindings)
		if err != nil {
			return err
		}
		if input.Plan != nil {
			input.Plan.ProductionCheckRole = new(w.productionCheckRole())
		}
		if err := w.outbox.keepTaskImportAncestry(ctx, issue, stage, source, &input); err != nil {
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
		receiptBody, err = json.Marshal(receipt)
		if err != nil {
			return err
		}
	}
	if err := store.CompleteTaskWorkflowImport(ctx, w.pool, issue, stage.ID, receiptBody, source.processes(issue, input)); err != nil {
		return err
	}
	return w.forwardTaskWorkflowReports(ctx, issue, stage)
}

func (w *workflowRuntime) forwardTaskWorkflowReports(ctx context.Context, issue string, stage store.TaskWorkflowImportStage) error {
	pending, err := store.ReadTaskWorkflowReports(ctx, w.pool, issue)
	if err != nil || len(pending) == 0 {
		return err
	}
	client, ok := w.dispatch.(dispatch.RunReports)
	if !ok {
		return fmt.Errorf("task report submission unavailable for %s", issue)
	}
	var input dispatch.TaskWorkflowImport
	if err := json.Unmarshal(stage.Payload, &input); err != nil {
		return fmt.Errorf("read imported launches of %s: %w", issue, err)
	}
	var source store.LegacyTaskSource
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return fmt.Errorf("read retained review inputs of %s: %w", issue, err)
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
		run := slices.IndexFunc(source.Runs, func(run store.LegacyTaskRun) bool { return run.ID(issue) == attempt.ID })
		if run < 0 && attempt.Role == string(claim.RoleReviewer) {
			return fmt.Errorf("review report %s has no corresponding retained positional run", queued.Attempt)
		}
		if run >= 0 {
			if err := verifyImportedReviewInputs(issue, source, stage.Tasks, source.Runs[run], *attempt, queued.Facts.Commit); err != nil {
				return err
			}
		}
		facts, err := importedLegacyReportFacts(input.Attempts, *attempt, queued.Facts)
		if err != nil {
			return err
		}
		receipt, err := client.SubmitRunReport(ctx, issue, queued.Attempt, report.Submission{
			Launch: queued.Launch, BindingID: attempt.Launches[launch].BindingID, Session: queued.Session, Facts: facts,
		})
		if err != nil {
			receipt, err = existingLegacyReport(ctx, client, issue, queued, facts, err)
			if err != nil {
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
	Phases       []legacyTaskPhaseReport        `json:"phases"`
	PersonWait   *dispatch.TaskImportPersonWait `json:"person_wait"`
	Outbox       []record.OutboxRow             `json:"outbox"`
	PlanVersions []struct {
		Generation int64  `json:"generation"`
		Version    int    `json:"version"`
		Source     string `json:"source"`
		Artifact   string `json:"artifact_id"`
	} `json:"plan_versions"`
	Experiments []struct {
		Plan string `json:"plan"`
	} `json:"experiments"`
}

type legacyTaskPhaseReport struct {
	Task        string                 `json:"step_task"`
	Place       int                    `json:"step_place"`
	Claim       string                 `json:"claim"`
	Role        string                 `json:"role"`
	Entry       int64                  `json:"entry"`
	Commit      string                 `json:"handoff_commit"`
	Handoff     string                 `json:"handoff_record"`
	Version     int                    `json:"handoff_version"`
	Body        string                 `json:"handoff_report"`
	Session     string                 `json:"handoff_session"`
	Summary     string                 `json:"summary"`
	Verdict     string                 `json:"verdict"`
	CompletedAt *time.Time             `json:"completed_at"`
	Decision    *record.ReviewDecision `json:"decision"`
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
	run  store.LegacyTaskRun
	task legacyTaskDefinition
}

func convertTaskWorkflow(issue string, stage store.TaskWorkflowImportStage, team string, source legacyTaskWorkflow, bindings []store.LegacyTaskBinding) (dispatch.TaskWorkflowImport, error) {
	var all []legacyTaskDefinition
	if err := json.Unmarshal(stage.Tasks, &all); err != nil {
		return dispatch.TaskWorkflowImport{}, fmt.Errorf("decode staged tasks of %s: %w", issue, err)
	}
	source.Runs = source.runsWithEndedReports(issue)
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
	for _, assigned := range source.Experiments {
		if assigned.Plan != "" {
			plan.Group = assigned.Plan
			break
		}
	}
	live, err := source.LiveTaskLaunches(issue, stage.Generation, bindings)
	if err != nil {
		return dispatch.TaskWorkflowImport{}, err
	}
	queued, err := source.QueuedTaskRuns(issue)
	if err != nil {
		return dispatch.TaskWorkflowImport{}, err
	}
	definitions := make(map[legacyTaskPlace]legacyTaskDefinition)
	selected := make(map[string]legacyTaskDefinition)
	input := dispatch.TaskWorkflowImport{ID: stage.ID, Attempts: []dispatch.TaskImportAttempt{}, PersonWait: source.PersonWait}
	if input.PersonWait != nil {
		input.PersonWait.ID = importUUID(stage.ID, "person wait/"+input.PersonWait.AskID)
	}
	for _, task := range all {
		if task.Generation != generation {
			continue
		}
		task.Kind = "step"
		definitions[legacyTaskPlace{task.LegacyTask, task.Kind, task.Place}] = task
		selected[task.ID] = task
		plan.Tasks = append(plan.Tasks, dispatch.TaskImportPlanTask{WorkflowTask: task.WorkflowTask, Text: task.Body})
		if task.Stopped {
			input.Stopped = append(input.Stopped, task.ID)
		}
	}
	input.Plan = &plan
	latest := make(map[string]int)
	current := make(map[string]int)
	owned := make(map[string]string)
	var converted []importedTaskRun
	for _, run := range source.Runs {
		id := run.ID(issue)
		binding, serves := live[id]
		_, waits := queued[id]
		if run.Starts < 1 || run.Generation != stage.Generation && !serves && !waits {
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
		if task.Stopped && run.State == "open" {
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
		if previous, found := latest[task.ID]; found {
			attempt.Previous = input.Attempts[previous].ID
		}
		if serves || waits {
			if other := owned[task.ID]; other != "" && other != id {
				return dispatch.TaskWorkflowImport{}, fmt.Errorf("%w: selected task %s of %s owns runs %s and %s", store.ErrRetainedTaskInput, task.ID, issue, other, id)
			}
			owned[task.ID] = id
		}
		if owner := owned[task.ID]; owner == "" || owner == id {
			if previous, found := current[task.ID]; found {
				input.Attempts[previous].Current = false
			}
			attempt.Current = true
			current[task.ID] = len(input.Attempts)
		}
		attempt.Launches = source.launches(attempt.ID, issue, task, run, bindings, binding)
		attempt.Report, attempt.Decision = legacyResult(issue, attempt, run)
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
		latest[task.ID] = len(input.Attempts)
		input.Attempts = append(input.Attempts, attempt)
		converted = append(converted, importedTaskRun{run: run, task: task})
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
		input.Attempts[i].Inputs = source.inputs(i, row, converted, input.Attempts)
		if row.run.Role == string(claim.RoleReviewer) && row.run.State == "open" && input.Attempts[i].Report == nil {
			for j := range input.Attempts[i].Launches {
				launch := &input.Attempts[i].Launches[j]
				if launch.Retired || launch.Placement == nil ||
					verifyImportedReviewInputs(issue, source.LegacyTaskSource, stage.Tasks, row.run, input.Attempts[i], launch.Placement.Revision) == nil {
					continue
				}
				launch.Retired, launch.EndResult = true, report.CheckoutMismatch
			}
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
	}
	if len(input.Plan.Tasks) == 0 {
		input.Plan = nil
	}
	return input, nil
}

func (s legacyTaskWorkflow) runsWithEndedReports(issue string) []store.LegacyTaskRun {
	type completion struct {
		record.StepRecord
		ambiguous bool
	}
	ended := make(map[string]completion)
	for _, row := range s.Outbox {
		if row.Kind != record.OutboxKindStepRecord || row.Issue != issue {
			continue
		}
		var write record.StepRecord
		if json.Unmarshal(row.Payload, &write) != nil || write.ID == "" || write.EndedAt == nil || write.Result == nil {
			continue
		}
		if prior, found := ended[write.ID]; found &&
			(prior.ambiguous || *prior.Result != *write.Result || legacyText(prior.EndCommit) != legacyText(write.EndCommit) ||
				legacyText(prior.Report) != legacyText(write.Report) || legacyText(prior.Session) != legacyText(write.Session) ||
				!sameLegacyPull(prior.StepPullRequest, write.StepPullRequest)) {
			ended[write.ID] = completion{StepRecord: write, ambiguous: true}
			continue
		}
		ended[write.ID] = completion{StepRecord: write}
	}
	runs := slices.Clone(s.Runs)
	for i := range runs {
		run := &runs[i]
		write, found := ended[run.Record.ID]
		if !found || write.ambiguous || run.State != "ended" || run.Kind != "step" || run.Record.Result != "" ||
			run.StartedAt == nil || write.StartedAt == nil || !run.StartedAt.Equal(*write.StartedAt) ||
			write.EndedAt.Before(*run.StartedAt) || write.Generation != uint64(run.Generation) ||
			write.Task != run.Task || write.Kind != run.Kind || write.Step != run.Place || write.Role != run.Role ||
			write.Agent != run.Claim || *write.Result != "passed" || write.EndCommit == nil ||
			!commitid.Valid(run.EndCommit) || *write.EndCommit != run.EndCommit {
			continue
		}
		if target := write.StepPullRequest; target != nil {
			known := run.PRRepo != "" || run.PRNumber != 0
			if target.Number <= 0 || target.Repo == "" ||
				known && !sameLegacyPull(target, &record.StepPullRequest{Repo: run.PRRepo, Number: run.PRNumber}) {
				continue
			}
			run.PRNumber, run.PRRepo = target.Number, target.Repo
		}
		run.Record.EndedAt, run.Record.Result, run.Record.EndCommit = write.EndedAt, *write.Result, *write.EndCommit
		run.Record.Session, run.Record.Model, run.Record.Report = legacyText(write.Session), legacyText(write.Model), legacyText(write.Report)
	}
	return runs
}

func legacyText(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func sameLegacyPull(a, b *record.StepPullRequest) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Number == b.Number && strings.EqualFold(a.Repo, b.Repo)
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
		var best *int
		for j, candidate := range converted {
			if j == index || candidate.task.ID != id || candidate.run.Record.Result != "passed" || !candidate.run.StartedNoLaterThan(row.run) {
				continue
			}
			if attests && !s.HasAttestationInput(row.run, candidate.run) {
				continue
			}
			if best == nil || converted[*best].run.StartedNoLaterThan(candidate.run) {
				best = new(j)
			}
		}
		if best != nil {
			inputs = append(inputs, dispatch.WorkflowInput{Attempt: attempts[*best].ID, Attests: attests})
		}
	}
	return inputs
}

func verifyImportedReviewInputs(issue string, source store.LegacyTaskSource, tasks json.RawMessage,
	run store.LegacyTaskRun, attempt dispatch.TaskImportAttempt, head string,
) error {
	if run.Role != string(claim.RoleReviewer) {
		return nil
	}
	var attested []string
	for _, edge := range attempt.Inputs {
		if edge.Attests {
			attested = append(attested, edge.Attempt)
		}
	}
	return source.RequireRetainedReviewCoverage(tasks, issue, attempt.Task, run, head, attested)
}

func (s legacyTaskWorkflow) placement(issue string, task legacyTaskDefinition, run store.LegacyTaskRun) *report.Placement {
	place := &report.Placement{Workspace: "issue", PlaceKey: run.Branch,
		Repository: cmp.Or(run.PRRepo, s.Issue.GitHubRepo, s.Issue.Repo), Revision: run.StartCommit, PullRequest: run.PRNumber}
	if run.Branch != "" && run.Branch != claim.IssueBranch(issue) {
		place.Workspace = "worktree"
	}
	if place.PlaceKey == "" {
		place.PlaceKey = importedTaskKey(task.WorkflowTask)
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
		servingPlace := *place
		if run.Role == string(claim.RoleReviewer) {
			for _, worker := range s.Claims {
				if worker.Token == serving.Claim && worker.Session == serving.Session && worker.Generation == serving.Number {
					servingPlace = worker.RetainedReviewPlacement(run, servingPlace)
					break
				}
			}
		}
		launches = append(launches, dispatch.TaskImportLaunch{BindingID: bindingID, WorkflowLaunch: dispatch.WorkflowLaunch{
			Number: serving.Number, Session: serving.Session, Agent: run.Claim, Placement: &servingPlace,
		}})
	}
	if len(launches) == 0 && (run.Record.Result == "passed" || run.Record.Result == "failed") {
		launches = append(launches, dispatch.TaskImportLaunch{BindingID: importUUID(id, "legacy report"), WorkflowLaunch: dispatch.WorkflowLaunch{
			Number: 1, Session: run.Record.Session, Retired: true, Agent: run.Claim, Placement: place,
		}})
	}
	return launches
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
	}
	receipt := &report.Receipt{
		ID: importUUID(attempt.ID, "settled report"), Issue: issue, Run: attempt.ID,
		Launch: launch.Number, Session: launch.Session, Status: report.Applied,
		Facts: report.Facts{Verdict: verdict, Commit: cmp.Or(run.EndCommit, run.Record.EndCommit), ReturnTo: run.Record.ReturnTo},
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
				fenced := launch.Retired && launch.EndResult == report.CheckoutMismatch
				if worker.Token != run.Claim || worker.Session == "" || worker.Session != launch.Session ||
					worker.Generation != launch.Number || worker.EndedGeneration == worker.Generation || launch.Retired && !fenced {
					continue
				}
				processes = append(processes, store.ImportedTaskProcess{
					TaskLaunch:      claim.TaskLaunch{Issue: issue, Task: importedTaskKey(input.Plan.Tasks[i].WorkflowTask), Attempt: attempt.ID, Launch: launch.Number},
					TaskLaunchProof: claim.TaskLaunchProof{TeamRun: attempt.TeamRun, BindingID: launch.BindingID},
					Claim:           worker.Token, Session: worker.Session, Generation: worker.Generation, DeliveryID: deliveryID,
					Fenced: fenced, Locator: worker.Locator,
				})
			}
		}
	}
	return processes
}
