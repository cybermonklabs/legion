package api

import (
	"context"
	"errors"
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
)

func (s *server) registerTaskPlan(w http.ResponseWriter, r *http.Request, issue string, generation uint64, grant credential.Grant, given plan.Plan, current *dispatch.WorkflowSnapshot, cancellations []dispatch.PlanTaskCancellation) {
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
	if current == nil {
		snapshot, err := client.WorkflowSnapshot(r.Context(), issue)
		if err != nil {
			s.refuseDispatchRead(w, r, issue, registerPlanRoute)
			return
		}
		current = &snapshot
	}
	attempt := s.outsidePlanAttempt(*current, grant)
	if attempt != "" {
		machine, ok := s.claimHolds(grant)
		if !ok || machine.Claim().Session != grant.Session {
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
	id := plan.PlanID(issue, generation)
	group := "owner"
	if held := current.Plan; held != nil && held.Generation == int64(generation) {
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
		ProductionCheckRole: s.productionCheckRole,
		Cancellations:       cancellations,
		PlanDocument:        &dispatch.PlanDocument{ArtifactID: given.ArtifactID, Version: given.Version},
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

func (s *server) outsidePlanSnapshot(ctx context.Context, issue string, grant credential.Grant) *dispatch.WorkflowSnapshot {
	client, ok := s.dispatch.(dispatch.TaskPlanClient)
	if !ok || issue == grant.Issue {
		return nil
	}
	current, err := client.WorkflowSnapshot(ctx, issue)
	if err != nil || current.Issue != issue || s.outsidePlanAttempt(current, grant) == "" {
		return nil
	}
	return &current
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

func (s *server) readImportedPlan(w http.ResponseWriter, r *http.Request, issue string, generation uint64, grant credential.Grant, given plan.Plan, blocks []dispatch.DocumentBlock) {
	client, ok := s.dispatch.(dispatch.TaskPlanClient)
	if !ok {
		s.refuseDispatchRead(w, r, issue, registerPlanRoute)
		return
	}
	current, err := client.WorkflowSnapshot(r.Context(), issue)
	if err != nil {
		s.refuseDispatchRead(w, r, issue, registerPlanRoute)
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
				prior, err := s.dispatch.PlanDocument(r.Context(), given.ArtifactID, version)
				if err != nil {
					s.refuseDispatchRead(w, r, issue, registerPlanRoute)
					return
				}
				if prior.IssueKey == issue && importedPlanTextChanged(prior.Blocks, blocks) {
					s.writeImportedPlanText(w, r, client, current, grant, given, selected.Version)
					return
				}
			}
		}
	}
	s.writeRefusal(w, r, intake.PlanRefused([]plan.Refusal{{Reason: "Give each runnable task one role and name its prerequisites in needs."}}))
}

func (s *server) writeImportedPlanText(w http.ResponseWriter, r *http.Request, client dispatch.TaskPlanClient, current dispatch.WorkflowSnapshot, grant credential.Grant, given plan.Plan, previous *int) {
	selected := current.Plan
	attempt := localPlanAttempt(current, current.Issue)
	var session string
	if attempt != "" {
		session = grant.Session
	}
	_, ok := s.putRegisteredTaskPlan(w, r, client, current.Issue, selected.ID, dispatch.TaskPlanWrite{
		Generation: uint64(selected.Generation), Source: selected.Source, Group: selected.Group,
		PlanAttempt: attempt, ArchitectSession: session, Tasks: []dispatch.WorkflowTask{},
		PlanDocument:    &dispatch.PlanDocument{ArtifactID: given.ArtifactID, Version: given.Version},
		PreviousVersion: previous,
	})
	if !ok {
		return
	}
	confirmed, err := client.WorkflowSnapshot(r.Context(), current.Issue)
	if err != nil {
		s.refuseDispatchRead(w, r, current.Issue, registerPlanRoute)
		return
	}
	registered := registeredPlan(given, nil, []string{})
	registered.Attempts = registeredPlanAttempts(confirmed, selected.ID)
	s.writeAnswer(w, r, AnswerPlanRegister, http.StatusOK, PlanRegisterResponse{Plan: registered})
}

func registeredPlanAttempts(snapshot dispatch.WorkflowSnapshot, planID string) []RegisteredAttempt {
	attempts := make(map[string]dispatch.WorkflowAttempt, len(snapshot.Attempts))
	for _, attempt := range snapshot.Attempts {
		if attempt.Current && attempt.PlanID == planID && attempt.Report == nil {
			attempts[attempt.ID] = attempt
		}
	}
	var waits []dispatch.WorkflowWait
	if snapshot.People != nil {
		waits = snapshot.People.Waits
	}
	var listed []RegisteredAttempt
	for _, slot := range snapshot.Tasks {
		attempt, found := attempts[slot.Attempt]
		if !found || slot.ClosedAt != nil || slot.Cancelled || attempt.TaskKey != slot.Key {
			continue
		}
		state := "waiting"
		if at := len(attempt.Launches) - 1; at >= 0 {
			launch := attempt.Launches[at]
			if launch.Session != "" && !launch.Retired && launch.EndedAt == nil && !slices.ContainsFunc(waits, func(wait dispatch.WorkflowWait) bool {
				taskWait := wait.TaskWait
				return wait.Current && taskWait != nil && taskWait.Current && taskWait.EndedAt == nil &&
					taskWait.Task == attempt.TaskKey && taskWait.Attempt == attempt.ID &&
					taskWait.Launch == launch.Number && taskWait.Session == launch.Session
			}) {
				state = "running"
			}
		}
		listed = append(listed, RegisteredAttempt{Task: slot.ID, TaskKey: slot.Key, Attempt: attempt.ID, State: state})
	}
	return listed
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
