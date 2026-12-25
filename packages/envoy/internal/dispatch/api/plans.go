package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type planRecordInput struct {
	Actor               *model.Actor                `json:"actor"`
	Generation          *int64                      `json:"generation" required:"true"`
	Source              *string                     `json:"source" enum:"default,owner" required:"true"`
	ArtifactID          *string                     `json:"artifact_id"`
	Version             *int                        `json:"version"`
	Tasks               []planTaskInput             `json:"tasks" required:"true"`
	Archives            []workflowstore.TaskArchive `json:"archives,omitempty"`
	PlanGroup           string                      `json:"plan_group,omitempty" enum:"owner,default,owner-alone"`
	ProductionCheckRole *string                     `json:"production_check_role,omitempty"`
}

type planTaskInput struct {
	ID          string                `json:"id" required:"true"`
	BlockID     string                `json:"block_id,omitempty"`
	Steps       []string              `json:"steps,omitempty"`
	Needs       *[]string             `json:"needs"`
	Attesters   *[]model.PlanAttester `json:"attesters"`
	Role        string                `json:"role,omitempty"`
	Type        string                `json:"type,omitempty"`
	Agent       string                `json:"agent,omitempty"`
	Model       string                `json:"model,omitempty"`
	Attests     []string              `json:"attests,omitempty"`
	Workspace   *string               `json:"workspace,omitempty" enum:"issue,worktree,pod"`
	Merges      *bool                 `json:"merges,omitempty"`
	Repository  string                `json:"repository,omitempty"`
	PullRequest int                   `json:"pull_request,omitempty"`
	RolePrompt  *string               `json:"role_prompt,omitempty"`
}

func (s *server) putIssuePlan(w http.ResponseWriter, r *http.Request) {
	var input planRecordInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putIssuePlanFrom(w, r, input, nil)
}

func (s *server) putIssuePlanFrom(w http.ResponseWriter, r *http.Request, input planRecordInput, unchanged func(workflowstore.Plan) bool) {
	actor, key, ok := s.requireIssueDaemon(w, r, input.Actor, "a plan")
	if !ok {
		return
	}
	if unchanged != nil {
		if id, err := uuid.Parse(r.PathValue("id")); err == nil {
			held, found, err := workflowstore.PlanOfIssue(r.Context(), s.deps.Store.Pool, key, id.String())
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if found && unchanged(held) {
				WriteJSON(w, http.StatusOK, planRecord(held))
				return
			}
		}
	}

	ctx := r.Context()
	var project string
	var writer issueWriter
	var archives map[string]workflowstore.TaskArchive
	taskForm := slices.ContainsFunc(input.Tasks, func(task planTaskInput) bool { return task.Role != "" })
	graphWrite := false
	if taskForm {
		if err := s.deps.Store.Pool.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		var err error
		writer, err = s.requestWriter(r, input.Actor)
		if err != nil || !writer.provesProjectDaemon(project) {
			writeError(w, r, apicode.StepWriter, "the issue's proven daemon selects its task plan")
			return
		}
		archives, err = s.verifyTaskArchives(ctx, input.Archives)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		current, err := workflowstore.NewestPlan(ctx, s.deps.Store.Pool, key)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		graphWrite = changesTaskPlanGraph(current, input.Tasks)
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if taskForm {
		if graphWrite {
			if err := lockIssueDependencyWrite(ctx, tx, project, writer.callerProject, issueWaitsInput{}, ""); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		err = store.LockOwnerAndRead(ctx, tx, store.IssueOwner(key),
			`select project_key from issues where key = $1`, []any{key}, &project)
		if err != nil || !writer.provesProjectDaemon(project) {
			if err == nil {
				err = errReportDaemon
			}
			s.writeHandlerError(w, r, err)
			return
		}
	} else {
		var ok bool
		project, ok = s.lockRecordedIssue(w, r, tx, key)
		if !ok {
			return
		}
	}
	var tasks []workflowstore.PlanTask
	if input.Tasks != nil {
		tasks = make([]workflowstore.PlanTask, len(input.Tasks))
		for index, task := range input.Tasks {
			tasks[index] = task.stored()
		}
	}
	document := input.document()
	var previous *workflowstore.Plan
	if taskForm {
		if err := s.bindPlanTaskIdentities(ctx, tx, key, document, tasks); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		previous, err = workflowstore.NewestPlan(ctx, tx, key)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if previous != nil && previous.Source == workflowstore.PlanSourceOwner &&
			input.Source != nil && *input.Source == workflowstore.PlanSourceDefault &&
			input.Generation != nil && previous.Generation >= *input.Generation {
			WriteJSON(w, http.StatusOK, planRecord(*previous))
			return
		}
		if !graphWrite && changesTaskPlanGraph(previous, input.Tasks) {
			s.writeHandlerError(w, r, errorf(apicode.RunReportConflict, "the plan's dependencies changed while it was being selected"))
			return
		}
		if previous.TaskForm() {
			if previous.Group != input.PlanGroup {
				writeError(w, r, apicode.PlanInput, "the recorded plan experiment group is fixed")
				return
			}
			if (previous.Group == "default" || previous.Group == "owner-alone") && !samePlanTaskStructure(previous.Tasks, tasks) {
				writeError(w, r, apicode.PlanInput, "the plan experiment allows task text edits only")
				return
			}
		}
	}
	written, set, err := workflowstore.PutPlan(r.Context(), tx, workflowstore.PlanWrite{
		ID: r.PathValue("id"), Issue: key, Project: &project, Source: input.Source,
		Generation: input.Generation, Document: document, Tasks: tasks, Group: input.PlanGroup,
		ProductionCheckRole: input.ProductionCheckRole,
	}, actor, time.Now())
	switch {
	case errors.Is(err, workflowstore.ErrPlanInput):
		writeError(w, r, apicode.PlanInput, err.Error())
		return
	case errors.Is(err, workflowstore.ErrPlanOtherIssue):
		writeError(w, r, apicode.PlanOtherIssue, err.Error())
		return
	case err != nil:
		s.writeHandlerError(w, r, err)
		return
	}
	if taskForm && len(set) != 0 {
		selected, err := workflowstore.NewestPlan(ctx, tx, key)
		if err == nil && selected != nil && selected.ID == written.ID {
			err = guardRemovedTasks(ctx, tx, key, previous, selected, archives)
		}
		if err == nil && selected != nil && selected.ID == written.ID {
			err = workflowstore.SyncTaskPlan(ctx, tx, key, previous, selected)
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	record := planRecord(written)
	var eventIssue *string
	if taskForm {
		eventIssue = &key
	}
	s.commitRecordWrite(w, r, tx, eventIssue, actor, set, model.PlanRecordedEventType, func(changed []string) any {
		return model.PlanRecordedEventPayload{PlanRecord: record, Changed: changed}
	}, record)
}

func changesTaskPlanGraph(previous *workflowstore.Plan, tasks []planTaskInput) bool {
	if !previous.TaskForm() || len(previous.Tasks) != len(tasks) {
		return true
	}
	byID := make(map[string]workflowstore.PlanTask, len(previous.Tasks))
	for _, task := range previous.Tasks {
		byID[task.ID] = task
	}
	for _, task := range tasks {
		prior, found := byID[task.ID]
		if !found || prior.Merges == nil && task.Merges != nil || prior.Merges != nil && (task.Merges == nil || *prior.Merges != *task.Merges) ||
			!stringSlicePointersEqual(prior.Needs, task.Needs) || !slices.Equal(prior.Attests, task.Attests) {
			return true
		}
	}
	return false
}

func stringSlicePointersEqual(a, b *[]string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return slices.Equal(*a, *b)
}

func (input planTaskInput) stored() workflowstore.PlanTask {
	return workflowstore.PlanTask{
		ID: input.ID, BlockID: input.BlockID, Steps: input.Steps, Needs: input.Needs,
		Attesters: input.Attesters, Role: input.Role, Type: input.Type, Agent: input.Agent, Model: input.Model,
		Attests: input.Attests, Workspace: input.Workspace, Merges: input.Merges,
		Repository: input.Repository, PullRequest: input.PullRequest, RolePrompt: input.RolePrompt,
	}
}

func samePlanTaskStructure(left, right []workflowstore.PlanTask) bool {
	return slices.EqualFunc(left, right, func(a, b workflowstore.PlanTask) bool {
		a.Text, a.Guidance, a.RolePrompt = "", model.PlanTaskGuidance{}, nil
		b.Text, b.Guidance, b.RolePrompt = "", model.PlanTaskGuidance{}, nil
		return reflect.DeepEqual(a, b)
	})
}

func (s *server) bindPlanTaskIdentities(ctx context.Context, tx pgx.Tx, issue string, document workflowstore.PlanDocument, tasks []workflowstore.PlanTask) error {
	if document.ArtifactID == "" || document.Version == 0 {
		return nil
	}
	id, err := uuid.Parse(document.ArtifactID)
	if err != nil {
		return errorf(apicode.PlanInput, "the task plan requires a valid document id")
	}
	var ref string
	err = tx.QueryRow(ctx, `select ref_key from artifacts where id = $1 and issue_key = $2 and kind = 'doc'`, id.String(), issue).Scan(&ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return errorf(apicode.PlanInput, "the task plan document does not belong to %s", issue)
	}
	if err != nil {
		return err
	}
	_, stored, err := s.loadVersion(ctx, tx, id.String(), document.Version)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && stored == nil {
		return errorf(apicode.PlanInput, "the task plan has no document version %d", document.Version)
	}
	if err != nil {
		return err
	}
	markdown, blocks, err := docs.VersionBlocks(*stored)
	if err != nil {
		return err
	}
	if err := docs.AddVersionTaskIdentities(ctx, tx, id.String(), ref, document.Version, blocks); err != nil {
		return err
	}
	byID := make(map[string]model.ArtifactBlock, len(blocks))
	for _, block := range blocks {
		if block.Type == "plan_task" && block.BlockID != "" {
			byID[block.ID] = block
		}
	}
	for i := range tasks {
		block := byID[tasks[i].ID]
		if block.BlockID == "" || tasks[i].BlockID != "" && tasks[i].BlockID != block.BlockID {
			return errorf(apicode.PlanInput, "task %s does not name its block in the selected plan document", tasks[i].ID)
		}
		tasks[i].BlockID = block.BlockID
	}
	if err := checkPlanTasksAgainstBlocks(markdown, ref, document.Version, blocks, byID, tasks); err != nil {
		return err
	}
	return bindPlanTaskBriefs(markdown, ref, blocks, byID, tasks)
}

func checkPlanTasksAgainstBlocks(markdown, document string, version int, blocks []model.ArtifactBlock, byID map[string]model.ArtifactBlock, tasks []workflowstore.PlanTask) error {
	roles := make(map[string]model.ArtifactBlock)
	details := make(map[string]bool)
	for _, block := range blocks {
		role, _ := planBlockAttribute(block, "role")
		switch {
		case block.Type == "plan_role":
			roles[block.ID] = block
		case block.Type == "plan_task" && role == "":
			details[block.ID] = true
		}
	}
	written := make(map[string]bool, len(tasks))
	for _, task := range tasks {
		written[task.ID] = true
		if err := checkPlanTaskAgainstBlock(markdown, document, version, byID[task.ID], roles, details, task); err != nil {
			return err
		}
	}
	for _, block := range blocks {
		if role, _ := planBlockAttribute(block, "role"); block.Type == "plan_task" && role != "" && !written[block.ID] {
			return errorf(apicode.PlanInput, "task %s's block in version %d of the plan document holds the role %q, and the plan holds no task %s",
				block.ID, version, role, block.ID)
		}
	}
	return nil
}

func checkPlanTaskAgainstBlock(markdown, document string, version int, block model.ArtifactBlock, roles map[string]model.ArtifactBlock, details map[string]bool, task workflowstore.PlanTask) error {
	differs := func(field, held, sent string) error {
		verb := "differs"
		if field == "needs" || field == "attests" {
			verb = "differ"
		}
		return errorf(apicode.PlanInput, "task %s's %s %s from its block in version %d of the plan document: the block holds %s, the plan holds %s",
			task.ID, field, verb, version, held, sent)
	}
	role, _ := planBlockAttribute(block, "role")
	if task.Role != role {
		return differs("role", strconv.Quote(role), strconv.Quote(task.Role))
	}
	if agent, _ := planBlockAttribute(block, "agent"); task.Agent != agent {
		return differs("agent", strconv.Quote(agent), strconv.Quote(task.Agent))
	}
	planRole, planned := roles[role]
	wantModel, _ := planBlockAttribute(block, "model")
	if wantModel == "" && planned {
		wantModel, _ = planBlockAttribute(planRole, "model")
	}
	if wantModel != "" && task.Model != wantModel {
		return differs("model", strconv.Quote(wantModel), strconv.Quote(task.Model))
	}
	if roleType, _ := planBlockAttribute(planRole, "type"); planned && roleType != "" && task.Type != roleType {
		return differs("type", strconv.Quote(roleType), strconv.Quote(task.Type))
	}
	var prompt *string
	if planned {
		prompt = new(planBlockBody(markdown, planRole))
	}
	if !sameStringPointer(prompt, task.RolePrompt) {
		return differs("role_prompt", pointedText(prompt), pointedText(task.RolePrompt))
	}
	var needs []string
	if task.Needs != nil {
		needs = *task.Needs
	}
	if held, sent := planBlockTaskIDs(block, "needs", document, details), sortedTaskIDs(needs); !slices.Equal(held, sent) {
		return differs("needs", fmt.Sprint(held), fmt.Sprint(sent))
	}
	if held, sent := planBlockTaskIDs(block, "attests", document, details), sortedTaskIDs(task.Attests); !slices.Equal(held, sent) {
		return differs("attests", fmt.Sprint(held), fmt.Sprint(sent))
	}
	var workspace *string
	if value, named := planBlockAttribute(block, "workspace"); named {
		workspace = &value
	}
	if !sameStringPointer(workspace, task.Workspace) {
		return differs("workspace", pointedText(workspace), pointedText(task.Workspace))
	}
	merges, heldMerges := "none", "none"
	if task.Merges != nil {
		merges = strconv.FormatBool(*task.Merges)
	}
	if value, named := planBlockAttribute(block, "merges"); named {
		heldMerges = value
	}
	if heldMerges != merges {
		return differs("merges", heldMerges, merges)
	}
	pull := "none"
	if task.Repository != "" || task.PullRequest != 0 {
		pull = strconv.Quote("https://github.com/" + task.Repository + "/pull/" + strconv.Itoa(task.PullRequest))
	}
	if value, named := planBlockAttribute(block, "pull_request"); named && value != "" {
		repository, number, ok := openingPullURLParts(value)
		if !ok || strings.ToLower(task.Repository) != repository || strconv.Itoa(task.PullRequest) != number {
			return differs("pull_request", strconv.Quote(value), pull)
		}
	} else if pull != "none" {
		return differs("pull_request", "none", pull)
	}
	return nil
}

func planBlockAttribute(block model.ArtifactBlock, name string) (string, bool) {
	for _, attribute := range block.Attributes {
		if attribute.Name == name {
			return attribute.Value, true
		}
	}
	return "", false
}

func planBlockTaskIDs(block model.ArtifactBlock, name, document string, details map[string]bool) []string {
	value, _ := planBlockAttribute(block, name)
	var ids []string
	for _, word := range strings.Fields(value) {
		if ref, ok := text.CanonicalBlockRef(word); ok && ref.IssueKey+"/"+ref.ID == document {
			word = ref.Block
		}
		if !details[word] {
			ids = append(ids, word)
		}
	}
	return sortedTaskIDs(ids)
}

func sortedTaskIDs(ids []string) []string {
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	return slices.Compact(sorted)
}

func sameStringPointer(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func pointedText(value *string) string {
	if value == nil {
		return "none"
	}
	return strconv.Quote(*value)
}

func (input planRecordInput) document() workflowstore.PlanDocument {
	var document workflowstore.PlanDocument
	if input.ArtifactID != nil {
		document.ArtifactID = *input.ArtifactID
	}
	if input.Version != nil {
		document.Version = *input.Version
	}
	return document
}

func (s *server) listProjectPlans(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := r.URL.Query()
	window, err := parsePlansWindow(query)
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	filter, err := parsePlansFilter(query)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if _, err := s.loadProject(r.Context(), s.deps.Store.Pool, key); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	finished, err := projectFinishedIssues(r.Context(), s.deps.Store.Pool, key, window, filter)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read := model.ProjectPlans{Project: key, Issues: finished.Issues}
	if filter.Limit > 0 {
		read.Total, read.FinishedTotal = &finished.Total, &finished.FinishedTotal
	}
	WriteJSON(w, http.StatusOK, read)
}

type finishedIssuesRead struct {
	Issues               []model.FinishedIssue
	Total, FinishedTotal int
}

func projectFinishedIssues(ctx context.Context, q store.Queryer, project string, window workflowstore.Window, filter workflowstore.PlansFilter) (finishedIssuesRead, error) {
	finished, err := workflowstore.ProjectPlans(ctx, q, project, window, filter)
	if err != nil {
		return finishedIssuesRead{}, err
	}
	read := finishedIssuesRead{
		Issues:        make([]model.FinishedIssue, len(finished.Issues)),
		Total:         finished.Total,
		FinishedTotal: finished.FinishedTotal,
	}
	for index, issue := range finished.Issues {
		listed := model.FinishedIssue{
			Issue: issue.Issue, Title: issue.Title, ClosedAt: issue.ClosedAt,
			Ratings:   make([]model.PlanRating, len(issue.Ratings)),
			StartedAt: issue.StartedAt, EndedAt: issue.EndedAt, FailedSteps: issue.FailedSteps,
			SetModelSteps: model.SetModelSteps(issue.SetModelSteps),
			Fixes:         issue.Fixes,
		}
		if issue.Plan != nil {
			plan := planRecord(*issue.Plan)
			listed.Plan = &plan
		}
		if issue.Experiment != nil {
			drawn := *issue.Experiment
			listed.Experiment, listed.Variant = &drawn.Experiment, &drawn.Variant
		}
		for place, rating := range issue.Ratings {
			listed.Ratings[place] = model.PlanRating(rating)
		}
		if issue.StartedAt != nil && issue.EndedAt != nil && !issue.EndedAt.Before(*issue.StartedAt) {
			seconds := int64(issue.EndedAt.Sub(*issue.StartedAt) / time.Second)
			listed.DurationSeconds = &seconds
		}
		read.Issues[index] = listed
	}
	return read, nil
}

const projectPlansLimitMax = 100

func parsePlansWindow(query url.Values) (workflowstore.Window, error) {
	since, until, err := parseWindow(windowBound{name: "since", text: query.Get("since")}, windowBound{name: "until", text: query.Get("until")})
	return workflowstore.Window{Since: since, Until: until}, err
}

func parsePlansFilter(query url.Values) (workflowstore.PlansFilter, error) {
	plannedOrRated, present, valid := parseQueryBool(query, "planned_or_rated", false, true)
	if present && !valid {
		return workflowstore.PlansFilter{}, errorf(apicode.InvalidQuery, "planned_or_rated must be true or false")
	}
	filter := workflowstore.PlansFilter{PlannedOrRated: plannedOrRated}
	if raw := query.Get("limit"); strings.TrimSpace(raw) != "" {
		limit, err := parseEventLimit(raw, projectPlansLimitMax)
		if err != nil {
			return workflowstore.PlansFilter{}, err
		}
		filter.Limit = limit
	}
	return filter, nil
}

func planRecord(plan workflowstore.Plan) model.PlanRecord {
	record := model.PlanRecord{
		ID: plan.ID, Issue: plan.Issue, Generation: plan.Generation, Source: plan.Source, PlanGroup: plan.Group,
		ProductionCheckRole: plan.ProductionCheckRole,
		Tasks:               make([]model.PlanTask, len(plan.Tasks)),
	}
	if plan.Document != nil {
		document := *plan.Document
		record.ArtifactID, record.Version = &document.ArtifactID, &document.Version
	}
	for index, task := range plan.Tasks {
		record.Tasks[index] = model.PlanTask(task)
	}
	return record
}
