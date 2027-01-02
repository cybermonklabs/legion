package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type retainedAncestryTask struct {
	ID                  string            `json:"task"`
	Generation          uint64            `json:"generation"`
	BlockID             string            `json:"block_id"`
	Needs               []string          `json:"needs"`
	Merges              bool              `json:"merges"`
	DoesNotMerge        bool              `json:"does_not_merge"`
	State               record.TaskState  `json:"state"`
	Kind                string            `json:"running_kind"`
	Position            int               `json:"position"`
	JoinAttempt         int               `json:"join_attempt"`
	StepWait            record.StepWait   `json:"step_wait"`
	PassedHead          string            `json:"passed_head"`
	JoinedHead          string            `json:"joined_head"`
	JoinedInputs        map[string]string `json:"joined_inputs"`
	EndedUnmerged       bool              `json:"ended_unmerged"`
	LegacyJoinEvidence  string            `json:"legacy_join_evidence"`
	PlanVersion         int               `json:"plan_version"`
	Branch              string            `json:"branch"`
	StartPullKnown      bool              `json:"start_pull_known"`
	StartPullRepository string            `json:"start_pull_repo"`
	StartPullNumber     int               `json:"start_pull_number"`
}

type retainedTaskPlan struct {
	Tasks []retainedAncestryTask `json:"tasks"`
	Steps []struct {
		Task       string        `json:"task"`
		Generation uint64        `json:"generation"`
		Position   int           `json:"position"`
		Role       string        `json:"role"`
		Type       stepplan.Type `json:"type"`
		AgentKey   string        `json:"agent_key"`
	} `json:"steps"`
}

func (a retainedTaskPlan) storedPlan(generation uint64) *record.StoredPlan {
	stored := &record.StoredPlan{Steps: make(map[string][]record.PlanStep), TaskAttestations: true}
	for _, t := range a.Tasks {
		if t.Generation == generation {
			stored.Tasks = append(stored.Tasks, record.PlanTask{Task: t.ID, BlockID: t.BlockID, Needs: t.Needs,
				Merges: t.Merges, DoesNotMerge: t.DoesNotMerge, State: t.State, Place: record.TaskPlace{Kind: t.Kind, Position: t.Position},
				JoinAttempt: t.JoinAttempt, StepWait: t.StepWait, PassedHead: t.PassedHead, JoinedHead: t.JoinedHead,
				JoinedInputs: t.JoinedInputs, EndedUnmerged: t.EndedUnmerged})
		}
	}
	for _, s := range a.Steps {
		if s.Generation == generation {
			stored.Steps[s.Task] = append(stored.Steps[s.Task], record.PlanStep{Task: s.Task, Position: s.Position, Role: s.Role, Type: s.Type, AgentKey: s.AgentKey})
		}
	}
	return stored
}

type preparedImportBasis struct {
	retainedTaskPlan
	Issue struct {
		Generation uint64 `json:"generation"`
		Repo       string `json:"repo"`
		GitHubRepo string `json:"github_repo"`
	} `json:"issue"`
	Pulls []struct {
		Number     int                     `json:"number"`
		Repository string                  `json:"repo"`
		Branch     string                  `json:"branch"`
		Generation uint64                  `json:"generation"`
		State      record.PullRequestState `json:"state"`
		Head       string                  `json:"head_sha"`
	} `json:"pull_requests"`
	Runs []store.LegacyTaskRun `json:"runs"`
}

type preparedPullChecker interface {
	CheckPreparedPull(context.Context, string, dispatch.PreparedPullCheck) (dispatch.PreparedPullAnswer, error)
}

func (w *workflowRuntime) keepPreparedTaskBranches(ctx context.Context, issue, team string, stage *store.TaskWorkflowImportStage,
	input *dispatch.TaskWorkflowImport, askDispatch bool,
) error {
	var archived retainedTaskPlan
	if err := json.Unmarshal(stage.Legacy, &archived); err != nil {
		return err
	}
	generation := uint64(stage.Generation)
	waiting := func(task retainedAncestryTask) bool {
		return task.Generation == generation && task.State == record.TaskRunning && task.Kind == record.PlaceStep && task.StepWait == "join"
	}
	if !slices.ContainsFunc(archived.Tasks, waiting) {
		return nil
	}
	basis, err := store.ReadTaskImportPreparedBasis(ctx, w.pool, issue, stage.Generation)
	if err != nil {
		return err
	}
	var live preparedImportBasis
	if err := json.Unmarshal(basis, &live); err != nil {
		return fmt.Errorf("read durable prepared inputs of %s: %w", issue, err)
	}
	plan := live.storedPlan(generation)
	var carried *record.StoredPlan
	if live.Issue.Generation != generation {
		carried = live.storedPlan(live.Issue.Generation)
	}
	var definitions []legacyTaskDefinition
	if err := json.Unmarshal(stage.Tasks, &definitions); err != nil {
		return err
	}
	for _, saved := range archived.Tasks {
		if !waiting(saved) {
			continue
		}
		actual := slices.IndexFunc(live.Tasks, func(task retainedAncestryTask) bool { return task.ID == saved.ID && task.Generation == generation })
		if actual < 0 || !samePreparedStart(saved, live.Tasks[actual]) {
			return fmt.Errorf("prepare retained task %s of %s: stale_inputs", saved.ID, issue)
		}
		index := slices.IndexFunc(definitions, func(d legacyTaskDefinition) bool {
			return d.Generation == stage.Generation && d.LegacyTask == saved.ID && d.Place == saved.Position && !d.Stopped
		})
		if index < 0 || input.Plan == nil {
			return fmt.Errorf("prepare retained task %s of %s: the selected native task is absent", saved.ID, issue)
		}
		ref := definitions[index]
		if serving := selectedPreparedAttempt(input, ref.ID); serving != nil && slices.ContainsFunc(serving.Launches, func(l dispatch.TaskImportLaunch) bool {
			return !l.Retired && l.Session != ""
		}) {
			continue
		}
		current := live.Tasks[actual]
		resolved, ready := plan.JoinInputs(current.ID)
		if carried != nil && !live.matchesCarriedStart(current, plan, carried, resolved, ready) {
			return fmt.Errorf("%w: stale_inputs for carried task %s of %s", store.ErrTaskWorkflowImportSourceChanged, saved.ID, issue)
		}
		if !ready && len(current.JoinedInputs) == 0 && preparedInputsStillOwed(plan, current.ID) {
			continue
		}
		if current.LegacyJoinEvidence != "" && current.LegacyJoinEvidence != "archived" {
			return fmt.Errorf("prepare retained task %s of %s: legacy_inputs_%s", saved.ID, issue, current.LegacyJoinEvidence)
		}
		if len(current.JoinedInputs) == 0 {
			return fmt.Errorf("prepare retained task %s of %s: legacy_inputs_missing", saved.ID, issue)
		}
		if !ready || !maps.Equal(resolved, current.JoinedInputs) {
			return fmt.Errorf("prepare retained task %s of %s: stale_inputs", saved.ID, issue)
		}
		check, err := live.preparedCheck(issue, current, w.repositories)
		if err != nil {
			return err
		}
		if !askDispatch {
			if _, err := importedPreparedInputs(input, ref, definitions, check.Inputs); err != nil {
				return fmt.Errorf("prepare retained task %s of %s: %w", saved.ID, issue, err)
			}
			continue
		}
		checker, ok := w.dispatch.(preparedPullChecker)
		if !ok {
			return fmt.Errorf("prepare retained task %s of %s: the authenticated prepared-pull reader is unavailable", saved.ID, issue)
		}
		answer, err := checker.CheckPreparedPull(ctx, issue, check)
		if err != nil {
			return err
		}
		pull, err := verifiedPreparedPull(issue, check, answer)
		if err != nil {
			return err
		}
		ended := false
		if previous := selectedPreparedAttempt(input, ref.ID); previous != nil {
			ended = slices.ContainsFunc(live.Runs, func(run store.LegacyTaskRun) bool {
				return run.Generation == stage.Generation && run.Task == saved.ID && run.Kind == record.PlaceStep &&
					run.Place == saved.Position && run.ID(issue) == previous.ID && run.State == "ended"
			})
		}
		if err := attachImportedPreparedPlacement(issue, team, stage.ID, saved.JoinAttempt, input, ref, definitions, check.Inputs, pull, ended); err != nil {
			return err
		}
	}
	stage.PreparedBasis = basis
	return nil
}

func samePreparedStart(saved, current retainedAncestryTask) bool {
	return saved.ID == current.ID && saved.Generation == current.Generation && saved.BlockID == current.BlockID &&
		saved.PlanVersion == current.PlanVersion && saved.Kind == current.Kind && saved.Position == current.Position &&
		saved.State == current.State && saved.StepWait == current.StepWait && saved.JoinAttempt > 0 && saved.JoinAttempt == current.JoinAttempt &&
		slices.Equal(saved.Needs, current.Needs) && saved.Branch == current.Branch && saved.JoinedHead == current.JoinedHead &&
		saved.StartPullKnown == current.StartPullKnown && saved.StartPullNumber == current.StartPullNumber &&
		saved.StartPullRepository == current.StartPullRepository
}

func (l preparedImportBasis) matchesCarriedStart(original retainedAncestryTask, history, carried *record.StoredPlan, inputs map[string]string, ready bool) bool {
	index := slices.IndexFunc(l.Tasks, func(task retainedAncestryTask) bool {
		return task.ID == original.ID && task.Generation == l.Issue.Generation
	})
	if index < 0 {
		return false
	}
	next := l.Tasks[index]
	next.Generation = original.Generation
	if original.StepWait == record.StepWaitJoin && next.StepWait == record.StepWaitNone {
		next.StepWait = record.StepWaitJoin
	}
	steps := history.Steps[original.ID]
	if !samePreparedStart(original, next) || !maps.Equal(original.JoinedInputs, next.JoinedInputs) ||
		!slices.ContainsFunc(steps, func(step record.PlanStep) bool { return step.Position == original.Position }) ||
		!slices.Equal(steps, carried.Steps[original.ID]) {
		return false
	}
	carriedInputs, carriedReady := carried.JoinInputs(original.ID)
	return ready == carriedReady && maps.Equal(inputs, carriedInputs)
}

func preparedInputsStillOwed(plan *record.StoredPlan, task string) bool {
	row, _ := plan.TaskOf(task)
	return slices.ContainsFunc(slices.Concat(row.Needs, plan.ImplementationInputs(task)), func(key string) bool {
		input, found := plan.TaskOf(key)
		return found && !input.State.StepsPassed()
	})
}

func (l preparedImportBasis) preparedCheck(issue string, task retainedAncestryTask, repos *repositories) (dispatch.PreparedPullCheck, error) {
	check := dispatch.PreparedPullCheck{
		Repository: cmp.Or(l.Issue.GitHubRepo, l.Issue.Repo), Branch: task.Branch,
		Head: task.JoinedHead, Task: task.ID, Generation: task.Generation, Attempt: task.JoinAttempt, Inputs: task.JoinedInputs,
	}
	if check.Branch == "" {
		check.Branch = record.PlanTask{Branch: task.Branch}.BranchOf(issue)
	}
	if check.Repository == "" || (check.Head != "" && !preparedCommit(check.Head)) {
		return check, fmt.Errorf("prepare retained task %s of %s: invalid_saved_pull", task.ID, issue)
	}
	repository, err := ghrepo.Parse("the retained task repository", check.Repository)
	if err != nil {
		return check, err
	}
	check.Repository = repos.serving(repository).String()
	if task.StartPullNumber > 0 && !repos.same(task.StartPullRepository, check.Repository) {
		return check, fmt.Errorf("prepare retained task %s of %s: invalid_saved_pull", task.ID, issue)
	}
	for _, head := range check.Inputs {
		if !preparedCommit(head) {
			return check, fmt.Errorf("prepare retained task %s of %s: legacy_inputs_contradictory", task.ID, issue)
		}
	}
	pinned := 0
	if task.StartPullKnown && check.Head != "" {
		pinned = task.StartPullNumber
	}
	var open int
	var openHead string
	for _, pull := range l.Pulls {
		if pull.Branch != check.Branch || !repos.same(pull.Repository, check.Repository) {
			continue
		}
		if pinned != 0 && pull.Number == pinned && pull.State != record.PullRequestOpen {
			if !preparedCommit(pull.Head) {
				return check, fmt.Errorf("prepare retained task %s of %s: invalid_saved_pull", task.ID, issue)
			}
			if pull.Head != check.Head {
				pinned = 0
				continue
			}
			if pull.Generation != task.Generation {
				return check, fmt.Errorf("prepare retained task %s of %s: invalid_saved_pull", task.ID, issue)
			}
			check.Number = pinned
			return check, nil
		}
		if pull.State != record.PullRequestOpen {
			continue
		}
		if pull.Number <= 0 || pull.Generation != task.Generation || !preparedCommit(pull.Head) {
			return check, fmt.Errorf("prepare retained task %s of %s: invalid_saved_pull", task.ID, issue)
		}
		open++
		check.Number, openHead = pull.Number, pull.Head
	}
	if open > 1 {
		return check, fmt.Errorf("prepare retained task %s of %s: ambiguous_saved_pull", task.ID, issue)
	}
	if pinned != 0 && open == 0 {
		check.Number = pinned
	}
	if open == 1 {
		if pinned != 0 && check.Number != pinned {
			return check, fmt.Errorf("prepare retained task %s of %s: wrong_number", task.ID, issue)
		}
		if check.Head != "" && check.Head != openHead {
			return check, fmt.Errorf("prepare retained task %s of %s: wrong_head", task.ID, issue)
		}
		check.Head = openHead
	}
	return check, nil
}

func verifiedPreparedPull(issue string, check dispatch.PreparedPullCheck, answer dispatch.PreparedPullAnswer) (dispatch.PreparedPull, error) {
	refuse := func(reason string) (dispatch.PreparedPull, error) {
		return dispatch.PreparedPull{}, fmt.Errorf("prepare retained task %s of %s: %s", check.Task, issue, reason)
	}
	if answer.Reason != "prepared" || answer.Pull == nil {
		return refuse(cmp.Or(answer.Reason, "pull_missing"))
	}
	if !answer.PreparedPlacementSupported {
		return refuse("prepared_placement_unsupported")
	}
	pull := *answer.Pull
	switch {
	case !strings.EqualFold(pull.Repository, check.Repository):
		return refuse("wrong_repository")
	case pull.Branch != check.Branch:
		return refuse("wrong_branch")
	case pull.Number <= 0 || check.Number != 0 && pull.Number != check.Number:
		return refuse("wrong_number")
	case !preparedCommit(pull.Head) || check.Head != "" && pull.Head != check.Head:
		return refuse("wrong_head")
	}
	pull.Repository = strings.ToLower(pull.Repository)
	return pull, nil
}

func preparedCommit(head string) bool { return commitid.Valid(head) && !commitid.Zero(head) }

func selectedPreparedAttempt(input *dispatch.TaskWorkflowImport, task string) *dispatch.TaskImportAttempt {
	for i := range input.Attempts {
		if a := &input.Attempts[i]; a.Current && a.Task == task {
			return a
		}
	}
	return nil
}

func attachImportedPreparedPlacement(issue, team, importID string, join int, input *dispatch.TaskWorkflowImport,
	definition legacyTaskDefinition, definitions []legacyTaskDefinition, heads map[string]string, pull dispatch.PreparedPull, ended bool,
) error {
	for i := range input.Plan.Tasks {
		if task := &input.Plan.Tasks[i]; task.ID == definition.ID {
			if task.PullRequest != 0 && (task.PullRequest != pull.Number || !strings.EqualFold(task.Repository, pull.Repository)) {
				return fmt.Errorf("prepare retained task %s of %s: conflicting imported pull identity", definition.LegacyTask, issue)
			}
			task.Repository, task.PullRequest = pull.Repository, pull.Number
			break
		}
	}
	edges, err := importedPreparedInputs(input, definition, definitions, heads)
	if err != nil {
		return fmt.Errorf("prepare retained task %s of %s: %w", definition.LegacyTask, issue, err)
	}
	attempt := selectedPreparedAttempt(input, definition.ID)
	if attempt == nil || ended || attempt.Report != nil || len(attempt.Launches) != 0 {
		var previous string
		if attempt != nil {
			for _, launch := range attempt.Launches {
				if !launch.Retired {
					return fmt.Errorf("prepare retained task %s of %s: prepared branch conflicts with a serving attempt", definition.LegacyTask, issue)
				}
			}
			previous, attempt.Current = attempt.ID, false
		}
		nativeID := importUUID(importID, fmt.Sprintf("prepared/%s/%d", definition.ID, join))
		input.Attempts = append(input.Attempts, dispatch.TaskImportAttempt{
			ID: nativeID, Task: definition.ID, TeamRun: team, Current: true, Previous: previous,
		})
		attempt = &input.Attempts[len(input.Attempts)-1]
	}
	attempt.Inputs = edges
	workspace, place := "issue", issue
	if definition.Workspace != nil && *definition.Workspace != "issue" {
		workspace, place = *definition.Workspace, issue+"/"+importedTaskKey(definition.WorkflowTask)
	}
	attempt.PreparedPlacement = &report.Placement{Workspace: workspace, PlaceKey: place, Repository: pull.Repository, PullRequest: pull.Number, Revision: pull.Head}
	return nil
}

func importedPreparedInputs(input *dispatch.TaskWorkflowImport, task legacyTaskDefinition, definitions []legacyTaskDefinition,
	heads map[string]string,
) ([]dispatch.WorkflowInput, error) {
	defs := make(map[string]legacyTaskDefinition)
	positions := make(map[string]int)
	for _, d := range definitions {
		if d.Generation == task.Generation {
			defs[d.ID] = d
			positions[d.LegacyTask]++
		}
	}
	var edges []dispatch.WorkflowInput
	seen := make(map[string]bool)
	for _, id := range slices.Concat(task.Needs, task.Attests) {
		attests := slices.Contains(task.Attests, id)
		source := selectedPreparedAttempt(input, id)
		if !preparedImportResult(source) {
			if !attests && slices.Contains(input.CompletedWithoutCommit, id) {
				continue
			}
			return nil, fmt.Errorf("stale_inputs: no current passed result for %s", id)
		}
		d := defs[id]
		key := d.LegacyTask
		if work := "work:" + key; positions[key] > 1 && d.Type != "implementation" && d.Role != "implementer" && heads[work] != "" {
			key = work
		}
		if head := heads[key]; head != "" {
			if source.Report.Commit != head {
				return nil, fmt.Errorf("stale_inputs for %s", id)
			}
			seen[key] = true
		}
		edge := dispatch.WorkflowInput{Attempt: source.ID, Attests: attests}
		if !slices.Contains(edges, edge) {
			edges = append(edges, edge)
		}
	}
	// A joined work head can differ from the only reported result of a legacy
	// task. The prepared-pull check proves that head without inventing a report.
	// Each saved result head must still name a current imported result.
	for key, head := range heads {
		if seen[key] || strings.HasPrefix(key, "work:") {
			continue
		}
		if !slices.ContainsFunc(input.Attempts, func(a dispatch.TaskImportAttempt) bool {
			return preparedImportResult(&a) && defs[a.Task].LegacyTask == key && a.Report.Commit == head
		}) {
			return nil, fmt.Errorf("stale_inputs: no current passed result for %s", key)
		}
	}
	return edges, nil
}

func preparedImportResult(a *dispatch.TaskImportAttempt) bool {
	if a == nil || !a.Current || a.Report == nil {
		return false
	}
	if a.Decision == "pass" {
		return true
	}
	r := a.Report
	pull := r.PullRequest
	if a.Decision != "" || a.LegacyReviewID <= 0 || a.Role != "reviewer" ||
		a.LegacyTask == "" || a.LegacyPlace <= 0 || r.Status != report.Historical ||
		r.Run != a.ID || r.Session == "" || r.HandoffID == "" || r.HandoffVersion <= 0 ||
		r.Verdict != "pass" || !preparedCommit(r.Commit) || pull == nil || pull.Repository == "" || pull.Number <= 0 {
		return false
	}
	// Keep the older approval pending. Dispatch decides whether the exact review
	// and its input attempts still stand when it commits the import.
	return slices.ContainsFunc(a.Launches, func(l dispatch.TaskImportLaunch) bool {
		p := l.Placement
		return l.Number == r.Launch && l.Session == r.Session && p != nil &&
			p.PullRequest == pull.Number && p.Revision == r.Commit && strings.EqualFold(p.Repository, pull.Repository)
	})
}

func importedTaskNeedsReadback(a dispatch.TaskImportAttempt) bool {
	return a.PreparedPlacement != nil || a.LegacyReviewID != 0 || strings.HasPrefix(a.Task, claim.RetroTaskPrefix) ||
		slices.ContainsFunc(a.Launches, func(l dispatch.TaskImportLaunch) bool { return l.Placement != nil })
}

func (w *workflowRuntime) verifyImportedTaskEvidence(ctx context.Context, issue string, input dispatch.TaskWorkflowImport) error {
	if !slices.ContainsFunc(input.Attempts, importedTaskNeedsReadback) {
		return nil
	}
	reader, ok := w.dispatch.(dispatch.TaskIssueClient)
	if !ok {
		return fmt.Errorf("verify task import of %s: import_readback_missing", issue)
	}
	snapshot, err := reader.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return err
	}
	if snapshot.Issue != issue || input.Plan == nil {
		return fmt.Errorf("verify task import of %s: import_readback_missing", issue)
	}
	for _, want := range input.Attempts {
		if !importedTaskNeedsReadback(want) {
			continue
		}
		actual, found := taskAttemptOf(snapshot, want.ID)
		if !found || actual.Task != want.Task || actual.TeamRun != want.TeamRun || actual.PlanID != input.Plan.ID {
			return fmt.Errorf("verify task import of %s attempt %s: imported_attempt_missing", issue, want.ID)
		}
		if strings.HasPrefix(want.Task, claim.RetroTaskPrefix) &&
			(actual.TaskKey != want.Task || actual.Definition.Role != string(claim.RoleRetro) || !slices.Equal(actual.Inputs, want.Inputs)) {
			return fmt.Errorf("verify retrospective import of %s attempt %s: original_source_missing", issue, want.ID)
		}
		if strings.HasPrefix(want.Task, claim.RetroTaskPrefix) {
			for _, launch := range want.Launches {
				if !slices.ContainsFunc(actual.Launches, func(got dispatch.WorkflowLaunch) bool {
					return got.Number == launch.Number && (got.BindingID == launch.BindingID || got.BindingID == "") && got.Session == launch.Session
				}) {
					return fmt.Errorf("verify retrospective import of %s attempt %s launch %d: original_binding_missing", issue, want.ID, launch.Number)
				}
			}
		}
		if want.LegacyReviewID != 0 && actual.LegacyReviewID != want.LegacyReviewID {
			return fmt.Errorf("verify task import of %s attempt %s: legacy_review_missing", issue, want.ID)
		}
		if p := want.PreparedPlacement; p != nil &&
			(snapshot.Plan == nil || snapshot.Plan.ID != input.Plan.ID || !actual.Current ||
				actual.PreparedPlacement == nil || *actual.PreparedPlacement != *p ||
				actual.Definition.PullRequest != p.PullRequest || !strings.EqualFold(actual.Definition.Repository, p.Repository)) {
			return fmt.Errorf("verify prepared task import of %s attempt %s: prepared_placement_missing", issue, want.ID)
		}
		for _, launch := range want.Launches {
			if launch.Placement != nil && !slices.ContainsFunc(actual.Launches, func(got dispatch.WorkflowLaunch) bool {
				return got.Number == launch.Number && got.Placement != nil && *got.Placement == *launch.Placement
			}) {
				return fmt.Errorf("verify task import of %s attempt %s launch %d: launch_placement_missing", issue, want.ID, launch.Number)
			}
		}
	}
	return nil
}
