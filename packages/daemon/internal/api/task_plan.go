package api

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

func (s *server) registerTaskPlan(w http.ResponseWriter, r *http.Request, generation uint64, req PlanRegisterRequest) {
	client, ok := s.dispatch.(dispatch.TaskPlanClient)
	if !ok {
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_UNAVAILABLE", "Dispatch cannot register the task plan")
		return
	}
	tasks, refusals := s.requestedTasks(req)
	if len(refusals) != 0 {
		s.writeRefusal(w, r, intake.PlanRefused(refusals))
		return
	}
	issue := req.Issue
	current, err := client.WorkflowSnapshot(r.Context(), issue)
	if err != nil {
		s.refuseDispatchRead(w, r, issue, registerPlanRoute)
		return
	}
	generation = max(generation, 1)
	id := plan.PlanID(issue, generation)
	group := "owner"
	if held := current.Plan; held != nil && held.Generation == int64(generation) {
		id = held.ID
		group = held.Group
	}
	selected, err := client.PutTaskPlan(r.Context(), issue, id, dispatch.TaskPlanWrite{
		Generation: generation, Source: "owner", Group: group, Tasks: tasks,
		ProductionCheckRole: s.productionCheckRole,
		PlanDocument:        &dispatch.PlanDocument{ArtifactID: req.ArtifactID, Version: req.Version},
	})
	if err != nil {
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && (refusal.Status == http.StatusConflict || refusal.Status == http.StatusBadRequest) {
			s.writeRefusal(w, r, intake.PlanRefused([]plan.Refusal{{Reason: refusal.Message}}))
			return
		}
		s.logRequestFailure(r, err, "api: Dispatch did not select the task plan", "issue", issue)
		s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_UNAVAILABLE", "Dispatch did not confirm the task plan selection")
		return
	}
	if selected.ArtifactID == nil || *selected.ArtifactID != req.ArtifactID || selected.Version == nil || *selected.Version != req.Version {
		s.writeRefusal(w, r, intake.PlanRefused([]plan.Refusal{{Reason: "Dispatch selected another document version."}}))
		return
	}
	had := make(map[string]bool)
	if current.Plan != nil && current.Plan.Generation == int64(generation) {
		for _, task := range current.Plan.Tasks {
			had[task.BlockID] = true
		}
	}
	running := make(map[string]bool)
	for _, slot := range current.Tasks {
		if slot.TeamRun != "" && slot.ClosedAt == nil && !slot.Cancelled {
			running[slot.Key] = true
		}
	}
	registered := RegisteredPlan{Version: req.Version, Tasks: make([]RegisteredTask, 0, len(selected.Tasks))}
	added := make([]string, 0)
	for _, task := range selected.Tasks {
		needs := task.Needs
		registered.Tasks = append(registered.Tasks, RegisteredTask{
			ID: task.ID, Role: task.Role, Agent: task.Agent, Model: task.Model, Needs: &needs, running: running[task.BlockID],
		})
		if !had[task.BlockID] {
			added = append(added, task.ID)
		}
	}
	registered.Added = &added
	s.writeAnswer(w, r, AnswerPlanRegister, http.StatusOK, PlanRegisterResponse{Plan: registered})
}

func (s *server) requestedTasks(req PlanRegisterRequest) ([]dispatch.WorkflowTask, []plan.Refusal) {
	defined := plan.Plan{Roles: make([]plan.PlanRole, len(req.Roles))}
	prompts := make(map[string]string, len(req.Roles))
	for i, role := range req.Roles {
		defined.Roles[i] = plan.PlanRole{Name: role.Name, Type: plan.Type(role.Type), Model: role.Model, Prompt: role.Prompt}
		if plan.SourceOf(role.Name, true) == plan.SourcePlan {
			prompts[role.Name] = role.Prompt
		}
	}
	roles := plan.RolesOf(defined, s.deployment)
	tasks := make([]dispatch.WorkflowTask, 0, len(req.Tasks))
	var refusals []plan.Refusal
	refused := 0
	refuse := func(task, reason string) {
		if refused++; refused <= plan.MostReasons {
			refusals = append(refusals, plan.Refusal{Task: task, Reason: reason})
		}
	}
	agents := make(map[string]dispatch.WorkflowTask)
	for _, requested := range req.Tasks {
		task, err := requestedTask(requested, roles, prompts)
		if err != nil {
			refuse(requested.ID, err.Error())
			continue
		}
		if held, shared := agents[task.Agent]; task.Agent != "" && shared && held.Model != task.Model {
			refuse(task.ID, fmt.Sprintf("tasks %s and %s name the agent %s on the models %s and %s, and one agent runs on one model",
				held.ID, task.ID, task.Agent, modelName(held.Model), modelName(task.Model)))
			continue
		} else if task.Agent != "" && !shared {
			agents[task.Agent] = task
		}
		tasks = append(tasks, task)
	}
	if left := refused - plan.MostReasons; left > 0 {
		refusals = append(refusals, plan.Refusal{Reason: fmt.Sprintf(
			"Legion leaves out %d more of the tasks it refuses: this answer names the first %d.", left, plan.MostReasons)})
	}
	return tasks, refusals
}

func modelName(model string) string {
	return cmp.Or(model, "the default model")
}

func requestedTask(task PlanTaskRequest, roles map[string]plan.RoleDef, prompts map[string]string) (dispatch.WorkflowTask, error) {
	if task.ID == "" || task.Role == "" {
		return dispatch.WorkflowTask{}, errors.New("a runnable task needs an id and one role")
	}
	definition := roles[task.Role]
	text, planned := prompts[task.Role]
	typ := string(definition.Type)
	if plan.SourceOf(task.Role, planned) == plan.SourceNone {
		typ = task.Type
	}
	if task.Role == "joiner" {
		typ = "joining"
	}
	repository, number, err := authoredPullRequest(task.PullRequest)
	if err != nil {
		return dispatch.WorkflowTask{}, err
	}
	needs := task.Needs
	if needs == nil {
		needs = []string{}
	}
	var prompt *string
	if planned {
		prompt = &text
	}
	return dispatch.WorkflowTask{
		ID: task.ID, Role: task.Role, Type: typ, Agent: task.Agent, Model: cmp.Or(task.Model, definition.Model),
		Attests: task.Attests, Needs: needs, Workspace: task.Workspace, Merges: task.Merges,
		Repository: repository, PullRequest: number, RolePrompt: prompt,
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
