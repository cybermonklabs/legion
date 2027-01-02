package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// taskImportPending refuses a plan write while a task workflow import that it waits on is pending: the
// write leaves no row in the store, so a rollback past 20261228153458_task_workflow_imports could not
// see that Dispatch holds the plan (docs/rollbacks/20261228153458_task_workflow_imports.md).
const taskImportPending = "TASK_IMPORT_PENDING"

// refuseWhileTaskImportPending answers TASK_IMPORT_PENDING, or RECORD_UNAVAILABLE where it cannot read
// the imports, and reports true while the import of issue is pending, or, for an issue the daemon has
// not recorded, the import of root. Call it before the plan write to Dispatch.
func (s *server) refuseWhileTaskImportPending(w http.ResponseWriter, r *http.Request, issue, root string) bool {
	pending, err := store.PendingTaskImportOfPlan(r.Context(), s.pool, issue, root)
	if err != nil {
		s.logRequestFailure(r, err, "api: read whether a task workflow import holds back the plan", "issue", issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE",
			fmt.Sprintf("could not read whether the task workflow of %s is still being imported", issue))
		return true
	}
	if pending != "" {
		s.writeFailure(w, r, http.StatusServiceUnavailable, taskImportPending, fmt.Sprintf(
			"the daemon has not finished importing the task workflow of %s into Dispatch, so register_plan recorded nothing; call register_plan again in a few minutes",
			pending))
		return true
	}
	return false
}

func (s *server) registerTaskPlan(w http.ResponseWriter, r *http.Request, req PlanRegisterRequest, generation uint64, grant credential.Grant, given plan.Plan, current *dispatch.WorkflowSnapshot) {
	issue := req.Issue
	client, ok := s.dispatch.(dispatch.TaskPlanClient)
	if !ok {
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_UNAVAILABLE", "Dispatch cannot register the task plan")
		return
	}
	tasks, refusals := s.authoredTasks(given)
	if len(refusals) != 0 {
		s.writeRefusal(w, r, intake.PlanRefused(refusals))
		return
	}
	if s.refuseWhileTaskImportPending(w, r, issue, grant.Tree) {
		return
	}
	if current == nil {
		snapshot, err := client.WorkflowSnapshot(r.Context(), issue)
		if err != nil {
			s.refuseDispatchRead(w, r, issue, registerPlanRoute, err)
			return
		}
		current = &snapshot
	}
	attempt := s.outsidePlanAttempt(*current, grant)
	if attempt != "" {
		held, ok := s.claimHolds(grant)
		if !ok || held.Session != grant.Session {
			s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
			return
		}
		if current.Plan != nil {
			generation = uint64(current.Plan.Generation)
		}
	} else {
		attempt = localPlanAttempt(*current, issue)
	}
	generation = max(generation, 1)
	held := current.Plan
	if len(tasks) == 0 && !canRegisterEmptyTaskPlan(current, given, generation) {
		s.writeRefusal(w, r, intake.PlanRefused([]plan.Refusal{{Reason: "An empty plan with cancellations must amend the selected task-form document."}}))
		return
	}
	id := plan.PlanID(issue, generation)
	group := "owner"
	if held != nil && held.Generation == int64(generation) {
		id = held.ID
		group = held.Group
	}
	var session string
	if attempt != "" {
		session = grant.Session
	}
	selected, ok := s.putRegisteredTaskPlan(w, r, client, issue, id, dispatch.TaskPlanWrite{
		PlanAttempt: attempt, ArchitectSession: session,
		Generation: generation, Source: "owner", Group: group, Tasks: tasks,
		Cancellations: req.Cancellations,
		Transfers:     req.Transfers,
		Archives:      req.Archives,
		PlanDocument:  &dispatch.PlanDocument{ArtifactID: given.ArtifactID, Version: given.Version},
	})
	if !ok {
		return
	}
	had := make(map[string]bool)
	if current.Plan != nil && current.Plan.Generation == int64(generation) {
		for _, task := range current.Plan.Tasks {
			had[task.BlockID] = true
		}
	}
	registered := RegisteredPlan{Version: given.Version, Tasks: make([]RegisteredTask, 0, len(selected.Tasks))}
	added := make([]string, 0)
	for _, task := range selected.Tasks {
		needs := task.Needs
		registered.Tasks = append(registered.Tasks, RegisteredTask{
			ID: task.ID, Role: task.Role, Agent: task.Agent, Model: task.Model, Steps: []string{}, Needs: &needs,
		})
		if !had[task.BlockID] {
			added = append(added, task.ID)
		}
	}
	registered.Added = &added
	s.writeAnswer(w, r, AnswerPlanRegister, http.StatusOK, PlanRegisterResponse{Plan: registered})
}

func canRegisterEmptyTaskPlan(current *dispatch.WorkflowSnapshot, given plan.Plan, generation uint64) bool {
	held := current.Plan
	if held == nil || held.Source != "owner" || held.Generation != int64(generation) || held.Version == nil {
		return false
	}
	if given.Version < *held.Version {
		return true
	}
	if held.ArtifactID == nil || *held.ArtifactID != given.ArtifactID {
		return false
	}
	if len(held.Tasks) > 0 {
		return !current.PositionalPlan()
	}
	return held.Tasks != nil && *held.Version == given.Version &&
		slices.ContainsFunc(current.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Cancelled })
}

func (s *server) putRegisteredTaskPlan(w http.ResponseWriter, r *http.Request, client dispatch.TaskPlanClient, issue, id string, write dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, bool) {
	selected, err := client.PutTaskPlan(r.Context(), issue, id, write)
	if err != nil {
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && (refusal.Status == http.StatusConflict || refusal.Status == http.StatusBadRequest) {
			s.writeRefusal(w, r, intake.PlanRefused([]plan.Refusal{{Reason: refusal.Message}}))
			return dispatch.WorkflowPlan{}, false
		}
		if refusal != nil && refusal.Status == http.StatusForbidden && write.PreviousVersion != nil {
			s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
			return dispatch.WorkflowPlan{}, false
		}
		s.logRequestFailure(r, err, "api: Dispatch did not select the task plan", "issue", issue)
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_UNAVAILABLE", "Dispatch did not confirm the task plan selection")
		return dispatch.WorkflowPlan{}, false
	}
	if selected.ArtifactID == nil || *selected.ArtifactID != write.ArtifactID || selected.Version == nil || *selected.Version != write.Version {
		s.writeRefusal(w, r, intake.PlanRefused([]plan.Refusal{{Reason: "Dispatch selected another document version."}}))
		return dispatch.WorkflowPlan{}, false
	}
	return selected, true
}

func localPlanAttempt(current dispatch.WorkflowSnapshot, issue string) string {
	if held := current.PlanTask; held != nil {
		for _, owner := range current.Attempts {
			if owner.ID == held.Attempt && owner.Current && (owner.TeamIssue == "" || owner.TeamIssue == issue) {
				return owner.ID
			}
		}
	}
	return ""
}

// outsidePlanSnapshot reads the Dispatch workflow snapshot of issue where issue is not the grant's.
// It answers the snapshot it read, nil where Dispatch did not answer the read, and whether the
// grant's team holds that snapshot's plan task.
func (s *server) outsidePlanSnapshot(ctx context.Context, issue string, grant credential.Grant) (*dispatch.WorkflowSnapshot, bool) {
	client, ok := s.dispatch.(dispatch.TaskPlanClient)
	if !ok || issue == grant.Issue {
		return nil, false
	}
	current, err := client.WorkflowSnapshot(ctx, issue)
	if err != nil || current.Issue != issue {
		return nil, false
	}
	return &current, s.outsidePlanAttempt(current, grant) != ""
}

func (s *server) outsidePlanAttempt(current dispatch.WorkflowSnapshot, grant credential.Grant) string {
	held := current.PlanTask
	if current.Issue == grant.Issue || grant.Session == "" || held == nil || held.ID != "@plan" || held.Key != "@plan" ||
		held.Attempt == "" || held.TeamRun == "" || held.ClosedAt != nil || held.Cancelled {
		return ""
	}
	for _, owner := range current.Attempts {
		if owner.ID == held.Attempt && owner.Current && owner.Task == held.ID && owner.TaskKey == held.Key &&
			owner.TeamRun == held.TeamRun && owner.TeamIssue == grant.Issue && owner.TeamProject == s.dispatchProject {
			return owner.ID
		}
	}
	return ""
}

// planChanges answers, in the selected plan's order, the ids of the tasks of the selected plan in
// current, the issue's workflow snapshot, that the task plan in version of the document artifactID
// changes or removes. It answers none where Dispatch does not answer a read of the version or the
// version is no task plan the daemon can relay.
func (s *server) planChanges(r *http.Request, current dispatch.WorkflowSnapshot, artifactID string, version int) []string {
	issue := current.Issue
	if current.Plan == nil {
		return nil
	}
	unanswered := &heldAnswer{header: http.Header{}}
	approval, ok := s.documentOfIssue(unanswered, r, artifactID, issue, registerPlanRoute, version)
	if !ok || version > approval.LatestVersion {
		return nil
	}
	given, _, ok := s.planAt(unanswered, r, artifactID, dispatch.DocumentRef(issue, approval.Primary, approval.Slug), version, issue)
	if !ok || !given.TaskForm() {
		return nil
	}
	tasks, refusals := s.authoredTasks(given)
	if len(refusals) != 0 {
		return nil
	}
	next := make(map[string]dispatch.WorkflowTask, len(tasks))
	for _, task := range tasks {
		next[task.ID] = task
	}
	var changed []string
	for _, held := range current.Plan.Tasks {
		if task, kept := next[held.ID]; !kept || !sameTaskDefinition(held, task) {
			changed = append(changed, held.ID)
		}
	}
	return changed
}

// sameTaskDefinition reports whether two tasks run the same way, whatever their document text.
func sameTaskDefinition(a, b dispatch.WorkflowTask) bool {
	return a.Role == b.Role && a.Type == b.Type && a.Agent == b.Agent && a.Model == b.Model &&
		slices.Equal(a.Needs, b.Needs) && a.ChildIssue == b.ChildIssue && slices.Equal(a.Attests, b.Attests) &&
		equalPointed(a.Workspace, b.Workspace) && equalPointed(a.Merges, b.Merges) &&
		a.Repository == b.Repository && a.PullRequest == b.PullRequest
}

func equalPointed[T comparable](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func (s *server) readImportedPlan(w http.ResponseWriter, r *http.Request, issue string, generation uint64, grant credential.Grant, given plan.Plan, blocks []dispatch.DocumentBlock) {
	client, ok := s.dispatch.(dispatch.TaskPlanClient)
	if !ok {
		s.refuseDispatchReadDetail(w, r, issue, registerPlanRoute, "Dispatch does not serve task plans")
		return
	}
	current, err := client.WorkflowSnapshot(r.Context(), issue)
	if err != nil {
		s.refuseDispatchRead(w, r, issue, registerPlanRoute, err)
		return
	}
	selected := current.Plan
	if selected != nil && selected.ArtifactID != nil && *selected.ArtifactID == given.ArtifactID && selected.Version != nil {
		version := *selected.Version
		if version == given.Version && selected.TextEditBaseVersion == nil {
			s.writeAnswer(w, r, AnswerPlanRegister, http.StatusOK, PlanRegisterResponse{Plan: registeredPlan(given, nil, []string{})})
			return
		}
		if selected.Source == "owner" && selected.Generation > 0 && uint64(selected.Generation) == generation && version > 0 {
			if version == given.Version {
				s.writeImportedPlanText(w, r, client, current, grant, given, selected.TextEditBaseVersion)
				return
			}
			if version < given.Version {
				if len(given.Tasks) == 0 && !current.PositionalPlan() && len(selected.Tasks) != 0 {
					refusals := make([]plan.Refusal, 0, len(selected.Tasks))
					for _, task := range selected.Tasks {
						refusals = append(refusals, plan.Refusal{
							Task: task.ID, Reason: "This version removes the task. Give its ID and reason in cancellations.",
						})
					}
					s.writeRefusal(w, r, intake.PlanRefused(refusals))
					return
				}
				prior, err := s.dispatch.PlanDocument(r.Context(), given.ArtifactID, version)
				if err != nil {
					s.refuseDispatchRead(w, r, issue, registerPlanRoute, err)
					return
				}
				if prior.IssueKey == issue && importedPlanTextChanged(prior.Blocks, blocks) {
					s.writeImportedPlanText(w, r, client, current, grant, given, selected.Version)
					return
				}
			}
		}
	}
	refusals := plan.Supported(given, s.deployment)
	if len(refusals) == 0 {
		refusals = []plan.Refusal{{Reason: "Give each runnable task one role and name its prerequisites in needs."}}
	}
	s.writeRefusal(w, r, intake.PlanRefused(refusals))
}

func (s *server) writeImportedPlanText(w http.ResponseWriter, r *http.Request, client dispatch.TaskPlanClient, current dispatch.WorkflowSnapshot, grant credential.Grant, given plan.Plan, previous *int) {
	selected := current.Plan
	if s.refuseWhileTaskImportPending(w, r, current.Issue, grant.Tree) {
		return
	}
	attempt := localPlanAttempt(current, current.Issue)
	var session string
	if attempt != "" {
		session = grant.Session
	}
	receipt, ok := s.putRegisteredTaskPlan(w, r, client, current.Issue, selected.ID, dispatch.TaskPlanWrite{
		Generation: uint64(selected.Generation), Source: selected.Source, Group: selected.Group,
		PlanAttempt: attempt, ArchitectSession: session, Tasks: []dispatch.WorkflowTask{},
		PlanDocument:    &dispatch.PlanDocument{ArtifactID: given.ArtifactID, Version: given.Version},
		PreviousVersion: previous,
	})
	if !ok {
		return
	}
	registered := registeredPlan(given, nil, []string{})
	for _, attempt := range receipt.Attempts {
		registered.Attempts = append(registered.Attempts, RegisteredAttempt(attempt))
	}
	s.writeAnswer(w, r, AnswerPlanRegister, http.StatusOK, PlanRegisterResponse{Plan: registered})
}

func importedPlanTextChanged(before, after []dispatch.DocumentBlock) bool {
	if len(before) != len(after) {
		return false
	}
	changed := false
	for i, old := range before {
		next := after[i]
		if old.ID != next.ID || old.BlockID != next.BlockID || old.Type != next.Type || !maps.Equal(old.Attributes, next.Attributes) {
			return false
		}
		if old.Text != next.Text {
			if old.Type != plan.TaskBlockType {
				return false
			}
			changed = true
		}
	}
	return changed
}

func (s *server) authoredTasks(given plan.Plan) ([]dispatch.WorkflowTask, []plan.Refusal) {
	roles := plan.RolesOf(given, s.deployment)
	tasks := make([]dispatch.WorkflowTask, 0, len(given.Tasks))
	var refusals []plan.Refusal
	for _, authored := range given.Tasks {
		task, err := s.authoredTask(authored, roles)
		if err != nil {
			if len(refusals) < plan.MostReasons {
				refusals = append(refusals, plan.Refusal{Task: authored.ID, Reason: err.Error()})
			}
			continue
		}
		tasks = append(tasks, task)
	}
	return tasks, refusals
}

func (s *server) authoredTask(task plan.Task, roles map[string]plan.RoleDef) (dispatch.WorkflowTask, error) {
	input := task.Authored
	if input == nil || task.BlockID == "" {
		return dispatch.WorkflowTask{}, errors.New("a runnable task needs one role and a stable document block identity")
	}
	if task.MissingParent != "" || len(task.Unresolved) != 0 {
		return dispatch.WorkflowTask{}, errors.New("a task names a prerequisite or parent outside its selected plan")
	}
	definition := roles[input.Role]
	typ := string(definition.Type)
	if input.Role == "joiner" {
		typ = "joining"
	}
	model := input.Model
	if model == "" {
		model = definition.Model
	}
	repository, number, err := authoredPullRequest(input.PullRequest)
	if err != nil {
		return dispatch.WorkflowTask{}, err
	}
	needs := slices.Concat(task.Needs, task.OutsideIssue)
	if needs == nil {
		needs = []string{}
	}
	return dispatch.WorkflowTask{
		ID: task.ID, BlockID: task.BlockID, Role: input.Role, Type: typ, Agent: input.Agent, Model: model,
		Attests: input.Attests, Needs: needs, Workspace: input.Workspace, Merges: input.Merge,
		Repository: repository, PullRequest: number, ChildIssue: strings.TrimPrefix(task.IssueRef, "dispatch://"),
	}, nil
}

func authoredPullRequest(value string) (string, int, error) {
	if value == "" {
		return "", 0, nil
	}
	invalid := errors.New("pull_request needs a GitHub pull request URL")
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "https" || !strings.EqualFold(parsed.Host, "github.com") || parsed.User != nil || parsed.Fragment != "" || parsed.RawQuery != "" {
		return "", 0, invalid
	}
	parts := strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/")
	if len(parts) != 4 || parts[2] != "pull" {
		return "", 0, invalid
	}
	name := parts[0] + "/" + parts[1]
	number, err := strconv.Atoi(parts[3])
	if _, repoErr := ghrepo.Parse("pull request repository", name); err != nil || number <= 0 || repoErr != nil {
		return "", 0, invalid
	}
	return name, number, nil
}
