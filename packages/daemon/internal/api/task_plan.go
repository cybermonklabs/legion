package api

import (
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
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (s *server) registerTaskPlan(w http.ResponseWriter, r *http.Request, issue string, generation uint64, given plan.Plan) {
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
	current, err := client.WorkflowSnapshot(r.Context(), issue)
	if err != nil {
		s.refuseDispatchRead(w, r, issue, registerPlanRoute)
		return
	}
	generation = max(generation, 1)
	id := workflow.PlanID(issue, generation)
	group := "owner"
	if held := current.Plan; held != nil && held.Generation == int64(generation) {
		id = held.ID
		group = held.Group
	}
	selected, err := client.PutTaskPlan(r.Context(), issue, id, dispatch.TaskPlanWrite{
		Generation: generation, Source: "owner", Group: group, Tasks: tasks,
		ProductionCheckRole: s.productionCheckRole,
		PlanDocument:        &dispatch.PlanDocument{ArtifactID: given.ArtifactID, Version: given.Version},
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
	if selected.ArtifactID == nil || *selected.ArtifactID != given.ArtifactID || selected.Version == nil || *selected.Version != given.Version {
		s.writeRefusal(w, r, intake.PlanRefused([]plan.Refusal{{Reason: "Dispatch selected another document version."}}))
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
			ID: task.ID, Role: task.Role, Agent: task.Agent, Model: task.Model, Needs: &needs,
		})
		if !had[task.BlockID] {
			added = append(added, task.ID)
		}
	}
	registered.Added = &added
	s.writeAnswer(w, r, AnswerPlanRegister, http.StatusOK, PlanRegisterResponse{Plan: registered})
}

func (s *server) readImportedPlan(w http.ResponseWriter, r *http.Request, issue string, given plan.Plan) {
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
	if selected := current.Plan; selected != nil && selected.ArtifactID != nil && *selected.ArtifactID == given.ArtifactID &&
		selected.Version != nil && *selected.Version == given.Version {
		s.writeAnswer(w, r, AnswerPlanRegister, http.StatusOK, PlanRegisterResponse{Plan: registeredPlan(given, nil, []string{})})
		return
	}
	s.writeRefusal(w, r, intake.PlanRefused([]plan.Refusal{{Reason: "Give each runnable task one role and name its prerequisites in needs."}}))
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
	if task.MissingParent != "" || len(task.Unresolved) != 0 || len(task.OutsideIssue) != 0 {
		return dispatch.WorkflowTask{}, errors.New("a task names a prerequisite or parent outside its selected plan")
	}
	if input.Workspace != nil && *input.Workspace == "pod" && !s.deployment.PodSlots {
		return dispatch.WorkflowTask{}, fmt.Errorf("task %s asks for a pod of its own, and this deployment runs no pods", task.ID)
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
	needs := task.Needs
	if needs == nil {
		needs = []string{}
	}
	return dispatch.WorkflowTask{
		ID: task.ID, BlockID: task.BlockID, Role: input.Role, Type: typ, Agent: input.Agent, Model: model,
		Attests: input.Attests, Needs: needs, Workspace: input.Workspace, Merges: input.Merge,
		Repository: repository, PullRequest: number,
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
