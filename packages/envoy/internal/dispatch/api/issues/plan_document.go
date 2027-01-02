package issues

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) requireAuthoredCancellation(ctx context.Context, q core.Queryer, issue string, selected *workflowstore.Plan, replacement workflowstore.PlanDocument) error {
	_, _, blocks, err := s.readPlanTaskBlocks(ctx, q, issue, *selected.Document)
	if err != nil {
		return err
	}
	authored := make(map[string]bool, len(selected.Tasks))
	for _, block := range blocks {
		if block.Type != "plan_task" {
			continue
		}
		for _, attribute := range block.Attributes {
			if attribute.Name == "role" && attribute.Value != "" {
				authored[block.ID] = true
			}
		}
	}
	for _, task := range selected.Tasks {
		if !authored[task.ID] {
			return core.Errorf(apicode.PlanInput, "task %s in the selected plan document must use task-form before cancellation", task.ID)
		}
	}
	_, _, blocks, err = s.readPlanTaskBlocks(ctx, q, issue, replacement)
	if err != nil {
		return err
	}
	for _, block := range blocks {
		if block.Type == "plan_task" {
			return core.Errorf(apicode.PlanInput, "task %s must be removed from the new plan document before selecting an empty plan", block.ID)
		}
	}
	return nil
}

func (s *Server) bindPlanTaskIdentities(ctx context.Context, q core.Queryer, issue string, document workflowstore.PlanDocument, tasks []workflowstore.PlanTask) (bool, error) {
	if document.ArtifactID == "" || document.Version == 0 {
		return true, nil
	}
	ref, markdown, blocks, err := s.readPlanTaskBlocks(ctx, q, issue, document)
	if err != nil {
		return false, err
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
			return false, core.Errorf(apicode.PlanInput, "task %s does not name its block in the selected plan document", tasks[i].ID)
		}
		tasks[i].BlockID = block.BlockID
		tasks[i].Workspace = nil
		tasks[i].FixesDefect = ""
		var child string
		for _, attribute := range block.Attributes {
			switch attribute.Name {
			case "workspace":
				tasks[i].Workspace = new(attribute.Value)
			case "fixes_defect":
				tasks[i].FixesDefect = attribute.Value
			case "issue":
				child = strings.TrimPrefix(attribute.Value, "dispatch://")
			}
		}
		if child != tasks[i].ChildIssue {
			return false, core.Errorf(apicode.PlanInput, "task %s child_issue must match the selected plan document's issue", tasks[i].ID)
		}
	}
	if err := bindPlanTaskBriefs(markdown, ref, blocks, byID, tasks); err != nil {
		return false, err
	}
	return sameTaskGraph(issue, ref, blocks, tasks), nil
}

type planGraphTask struct {
	role, roleType, child string
	typed                 bool
	needs, attests        []string
	merges                *bool
}

func sameTaskGraph(issue, ref string, blocks []model.ArtifactBlock, tasks []workflowstore.PlanTask) bool {
	graph, read := taskGraphOf(issue, ref, blocks)
	if !read || len(graph) != len(tasks) {
		return false
	}
	given := make(map[string]bool, len(tasks))
	authored := make([]workflowstore.PlanTask, 0, len(tasks))
	for _, task := range tasks {
		want, held := graph[task.ID]
		var needs []string
		if task.Needs != nil {
			needs = *task.Needs
		}
		if !held || given[task.ID] || task.Role != want.role || !sameRoleType(task, want) || !sameWords(needs, want.needs) || !sameWords(task.Attests, want.attests) ||
			(task.Merges == nil) != (want.merges == nil) || task.Merges != nil && *task.Merges != *want.merges {
			return false
		}
		given[task.ID] = true
		authored = append(authored, workflowstore.PlanTask{
			ID: task.ID, Role: want.role, Type: want.roleType, Needs: &want.needs, Attests: want.attests, Merges: want.merges, ChildIssue: want.child,
		})
	}
	submitted, document := workflowstore.Plan{Issue: issue, Tasks: tasks}, workflowstore.Plan{Issue: issue, Tasks: authored}
	for i := range tasks {
		if control := os.Getenv("LEGION_CONTROL"); control == "no-effective-merge" || control == "no-role-type-or-merge" {
			break
		}
		if submitted.SeparatelyMerges(tasks[i]) != document.SeparatelyMerges(authored[i]) {
			return false
		}
	}
	return true
}

func sameRoleType(task workflowstore.PlanTask, want planGraphTask) bool {
	if control := os.Getenv("LEGION_CONTROL"); control == "no-role-type" || control == "no-role-type-or-merge" {
		return true
	}
	if want.typed {
		return task.Type == want.roleType
	}
	return report.IsProducerTask(task.Role, task.Type, nil) == report.IsProducerTask(want.role, "", nil)
}

func sameWords(given, want []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(given)), slices.Sorted(slices.Values(want)))
}

func taskGraphOf(issue, ref string, blocks []model.ArtifactBlock) (map[string]planGraphTask, bool) {
	document := "dispatch://" + issue + "/artifact/" + strings.TrimPrefix(ref, issue+"/")
	if ref == issue+"/spec" {
		document = "dispatch://" + issue + "/spec"
	}
	held, named := make(map[string]bool, len(blocks)), make(map[string]bool, len(blocks))
	attributesOf, parents, roleTypes := make(map[string]map[string]string), make(map[string]string), make(map[string]string)
	var order []string
	runnable := false
	for _, block := range blocks {
		held[block.ID] = true
		if block.Type != "plan_task" && block.Type != "plan_role" {
			continue
		}
		if block.ID == "" || named[block.ID] {
			return nil, false
		}
		named[block.ID] = true
		attributes := make(map[string]string, len(block.Attributes))
		for _, attribute := range block.Attributes {
			attributes[attribute.Name] = attribute.Value
		}
		if block.Type == "plan_role" {
			roleTypes[block.ID] = attributes["type"]
			continue
		}
		attributesOf[block.ID], order = attributes, append(order, block.ID)
		_, role := attributes["role"]
		runnable = runnable || role
		switch words := strings.Fields(attributes["parent"]); {
		case len(words) == 0:
		case len(words) > 1 || !strings.HasPrefix(words[0], "dispatch://"):
			return nil, false
		case strings.HasPrefix(words[0], document+"#b-"):
			if parents[block.ID] = documentBlockID(words[0]); parents[block.ID] == "" {
				return nil, false
			}
		}
	}
	elements, placed := make(map[string]bool), make(map[string]bool)
	var place func(id string, depth int) bool
	place = func(id string, depth int) bool {
		if placed[id] {
			return true
		}
		if depth > len(order) {
			return false
		}
		if upper, under := attributesOf[parents[id]]; under {
			if !place(parents[id], depth+1) {
				return false
			}
			elements[id] = elements[parents[id]] || upper["owner"] == ""
		}
		placed[id] = true
		return true
	}
	graph := make(map[string]planGraphTask, len(order))
	for _, id := range order {
		if !place(id, 0) {
			return nil, false
		}
	}
	for _, id := range order {
		attributes := attributesOf[id]
		role, authored := attributes["role"]
		if elements[id] {
			if authored {
				return nil, false
			}
			continue
		}
		if parent, under := parents[id]; under && !held[parent] {
			return nil, false
		}
		steps, owner := strings.TrimSpace(attributes["steps"]) != "", attributes["owner"] != ""
		switch {
		case authored && (role == "" || steps || owner):
			return nil, false
		case !authored && runnable && len(strings.Fields(attributes["attests"])) > 0 && !steps && !owner:
			role = "reviewer"
		case !authored:
			return nil, false
		}
		task := planGraphTask{role: role, child: strings.TrimPrefix(attributes["issue"], "dispatch://")}
		if roleType, defined := roleTypes[role]; defined && role != "joiner" {
			task.roleType, task.typed = roleType, true
		}
		if merges, explicit := attributes["merges"]; explicit {
			value, err := strconv.ParseBool(merges)
			if err != nil {
				return nil, false
			}
			task.merges = &value
		}
		graph[id] = task
	}
	local := func(word string) string {
		if strings.HasPrefix(word, "dispatch://") && !strings.HasPrefix(word, document+"#b-") {
			return ""
		}
		return documentBlockID(word)
	}
	otherIssue := func(word string) bool {
		rest, address := strings.CutPrefix(word, "dispatch://")
		key, _, _ := strings.Cut(rest, "#")
		key, _, _ = strings.Cut(key, "/")
		return address && key != issue && text.IsIssueKey(key)
	}
	resolve := func(words []string, needs bool) ([]string, bool) {
		var resolved []string
		seen := make(map[string]bool, len(words))
		for _, word := range words {
			id := local(word)
			switch _, task := graph[id]; {
			case needs && elements[id]:
				continue
			case needs && otherIssue(word):
				id = word
			case !task:
				return nil, false
			}
			if !seen[id] {
				seen[id] = true
				resolved = append(resolved, id)
			}
		}
		return resolved, true
	}
	for id, task := range graph {
		var resolved, attested bool
		task.needs, resolved = resolve(strings.Fields(attributesOf[id]["needs"]), true)
		task.attests, attested = resolve(strings.Fields(attributesOf[id]["attests"]), false)
		if !resolved || !attested {
			return nil, false
		}
		graph[id] = task
	}
	return graph, true
}

func documentBlockID(reference string) string {
	at := strings.LastIndex(reference, "#b-")
	if at < 0 {
		return reference
	}
	encoded := reference[at+len("#b-"):]
	if unpinned, version, pinned := strings.Cut(encoded, "@"); pinned {
		digits, numbered := strings.CutPrefix(version, "v")
		if !numbered || digits == "" || digits[0] == '0' || strings.Trim(digits, "0123456789") != "" {
			return ""
		}
		encoded = unpinned
	}
	id, _ := url.PathUnescape(encoded)
	return id
}

func (s *Server) readPlanTaskBlocks(ctx context.Context, q core.Queryer, issue string, document workflowstore.PlanDocument) (string, string, []model.ArtifactBlock, error) {
	id, err := uuid.Parse(document.ArtifactID)
	if err != nil {
		return "", "", nil, core.Errorf(apicode.PlanInput, "the task plan requires a valid document id")
	}
	var ref string
	err = q.QueryRow(ctx, `select ref_key from artifacts where id = $1 and issue_key = $2 and kind = 'doc'`, id.String(), issue).Scan(&ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil, core.Errorf(apicode.PlanInput, "the task plan document does not belong to %s", issue)
	}
	if err != nil {
		return "", "", nil, err
	}
	_, stored, err := documentkit.Of(s.Server).LoadVersion(ctx, q, id.String(), document.Version)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && stored == nil {
		return "", "", nil, core.Errorf(apicode.PlanInput, "the task plan has no document version %d", document.Version)
	}
	if err != nil {
		return "", "", nil, err
	}
	markdown, blocks, err := docs.VersionBlocks(id.String(), *stored)
	if err != nil {
		return "", "", nil, err
	}
	if err := docs.AddVersionTaskIdentities(ctx, q, id.String(), ref, document.Version, blocks); err != nil {
		return "", "", nil, err
	}
	return ref, markdown, blocks, nil
}

func (s *Server) putImportedPlanText(w http.ResponseWriter, r *http.Request, tx pgx.Tx, issue, project, id string, input core.PlanRecordInput, actor model.Actor) {
	ctx := r.Context()
	document := input.Document()
	if *input.PreviousVersion < 1 || *input.PreviousVersion >= document.Version {
		core.WriteError(w, r, apicode.PlanInput, "an imported plan text edit requires a later version of the selected document")
		return
	}
	held, err := workflowstore.NewestPlan(ctx, tx, issue)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !held.TaskForm() || held.ID != id || held.Document == nil || held.Document.ArtifactID != document.ArtifactID ||
		input.Generation == nil || *input.Generation != held.Generation || input.Source == nil || *input.Source != held.Source ||
		held.Source != workflowstore.PlanSourceOwner || input.PlanGroup != held.Group {
		s.WriteHandlerError(w, r, core.ErrReportStale)
		return
	}
	var imported []byte
	err = tx.QueryRow(ctx, `select contents->'attempts' from workflow_task_imports
		where issue_key = $1 and plan_id = $2::uuid`, issue, held.ID).Scan(&imported)
	if errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.PlanInput, "only a converted plan can select a positional text edit")
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if held.Document.Version == document.Version {
		if held.TextEditBaseVersion == nil || *held.TextEditBaseVersion != *input.PreviousVersion {
			s.WriteHandlerError(w, r, core.ErrReportStale)
			return
		}
		reply, err := importedPlanTextReply(ctx, tx, *held)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		routing.WriteJSON(w, http.StatusOK, reply)
		return
	}
	if held.Document.Version != *input.PreviousVersion {
		s.WriteHandlerError(w, r, core.ErrReportStale)
		return
	}
	tasks, err := s.importedPlanText(ctx, tx, issue, held, document, imported)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	written, set, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
		ID: held.ID, Issue: issue, Project: &project, Source: &held.Source, Generation: &held.Generation,
		Document: document, Tasks: tasks, Group: held.Group,
		TextEditBaseVersion: input.PreviousVersion,
	}, actor, time.Now())
	if errors.Is(err, workflowstore.ErrTaskStale) {
		s.WriteHandlerError(w, r, core.ErrReportStale)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	record := core.PlanRecord(written)
	reply, err := importedPlanTextReply(ctx, tx, written)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.commitRecordWrite(w, r, tx, set, func(fields []string) model.Event {
		return model.PlanRecorded.New(model.Event{}, actor, model.PlanRecordedEventPayload{PlanRecord: record, Changed: fields})
	}, reply)
}

func importedPlanTextReply(ctx context.Context, tx pgx.Tx, selected workflowstore.Plan) (model.PlanRecord, error) {
	selected.Tasks = slices.Clone(selected.Tasks)
	if err := RedactVisiblePlanVersions(ctx, tx, []workflowstore.MadePlan{{Plan: selected}}); err != nil {
		return model.PlanRecord{}, err
	}
	workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, selected.Issue)
	if err != nil {
		return model.PlanRecord{}, err
	}
	if workflow.Plan == nil || workflow.Plan.ID != selected.ID || workflow.Plan.Document == nil || *workflow.Plan.Document != *selected.Document {
		return model.PlanRecord{}, core.ErrReportStale
	}
	waits, err := workflow.TaskWaits(ctx, tx)
	if err != nil {
		return model.PlanRecord{}, err
	}
	waiting := make(map[string]bool)
	for _, wait := range waits {
		if wait.Current {
			waiting[wait.Attempt] = true
		}
	}
	record := core.PlanRecord(selected)
	for _, slot := range workflow.Tasks {
		if slot.ClosedAt != nil || slot.Cancelled {
			continue
		}
		attempt := workflow.Attempt(slot.Attempt)
		if attempt == nil || !attempt.Current || attempt.PlanID != selected.ID || attempt.TaskKey != slot.Key || attempt.Report != nil {
			continue
		}
		state := "waiting"
		if launch := attempt.LatestLaunch(); launch != nil && launch.Session != "" && !launch.Retired && launch.EndedAt == nil && !waiting[attempt.ID] {
			state = "running"
		}
		record.Attempts = append(record.Attempts, model.PlanAttemptSummary{Task: slot.ID, TaskKey: slot.Key, Attempt: attempt.ID, State: state})
	}
	return record, nil
}
