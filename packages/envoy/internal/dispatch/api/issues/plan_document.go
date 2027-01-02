package issues

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/results"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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

func (s *Server) bindPlanTaskIdentities(ctx context.Context, q core.Queryer, issue string, document workflowstore.PlanDocument, tasks []workflowstore.PlanTask) error {
	if document.ArtifactID == "" || document.Version == 0 {
		return nil
	}
	ref, markdown, blocks, err := s.readPlanTaskBlocks(ctx, q, issue, document)
	if err != nil {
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
			return core.Errorf(apicode.PlanInput, "task %s does not name its block in the selected plan document", tasks[i].ID)
		}
		tasks[i].BlockID = block.BlockID
		tasks[i].Workspace = nil
		tasks[i].FixesDefect = ""
		tasks[i].Check = nil
		var child string
		var mergeOf string
		var check, needs, role string
		for _, attribute := range block.Attributes {
			switch attribute.Name {
			case "workspace":
				tasks[i].Workspace = new(attribute.Value)
			case "fixes_defect":
				tasks[i].FixesDefect = attribute.Value
			case "issue":
				child = strings.TrimPrefix(attribute.Value, "dispatch://")
			case "merge_of":
				mergeOf = attribute.Value
			case "needs":
				needs = attribute.Value
			case "role":
				role = attribute.Value
			case "check":
				check = attribute.Value
			}
		}
		if child != tasks[i].ChildIssue {
			return core.Errorf(apicode.PlanInput, "task %s child_issue must match the selected plan document's issue", tasks[i].ID)
		}
		if mergeOf != tasks[i].MergeOf {
			return core.Errorf(apicode.PlanInput, "task %s merge_of must match the selected plan document", tasks[i].ID)
		}
		if check != "" {
			checkRef, ok := text.CanonicalBlockRef(check)
			if !ok || checkRef.Pin != 0 || checkRef.IssueKey == "" || checkRef.ID != "verification-md" || checkRef.Block == "" {
				return core.Errorf(apicode.PlanInput, "task %s needs one qualified check reference in Verification", tasks[i].ID)
			}
			merger := ""
			for _, need := range strings.Fields(needs) {
				slug := strings.TrimPrefix(need, "#b-")
				if local, ok := text.CanonicalBlockRef(need); ok && local.Pin == 0 && local.IssueKey+"/"+local.ID == ref {
					slug = local.Block
				}
				for _, task := range tasks {
					if task.ID == slug && task.MergeOf != "" {
						if merger != "" {
							return core.Errorf(apicode.PlanInput, "task %s needs exactly one named merger for its check", tasks[i].ID)
						}
						merger = task.ID
					}
				}
			}
			tasks[i].Check = &report.PlanCheck{Reference: check, Issue: checkRef.IssueKey, Block: checkRef.Block, Merger: merger}
			tasks[i].Role = cmp.Or(tasks[i].Role, role, "reviewer")
		}
	}
	return bindPlanTaskBriefs(markdown, ref, blocks, byID, tasks)
}

func (s *Server) bindApprovedTaskChecks(ctx context.Context, q core.Queryer, caller core.ProjectTie, previous, plan *workflowstore.Plan) error {
	for i := range plan.Tasks {
		task := &plan.Tasks[i]
		check := task.Check
		if check == nil {
			continue
		}
		mergerAt := slices.IndexFunc(plan.Tasks, func(candidate workflowstore.PlanTask) bool { return candidate.ID == check.Merger })
		if plan.MergeMode != workflowstore.ExplicitMerges || mergerAt < 0 {
			return core.Errorf(apicode.PlanInput, "task %s needs a named merger for its check", task.ID)
		}
		merger := plan.Tasks[mergerAt]
		if task.PullRequest != 0 || task.Repository != "" || task.ChildIssue != "" || task.MergeOf != "" ||
			task.Merges != nil && *task.Merges {
			return core.Errorf(apicode.PlanInput, "task %s cannot assign a pull request or deliver work when it names a post-merge check", task.ID)
		}
		if slices.Contains(task.Attests, merger.MergeOf) {
			return core.Errorf(apicode.PlanInput, "task %s checks delivery after %s and cannot attest its implementation input %s", task.ID, merger.ID, merger.MergeOf)
		}
		if err := matchAuthoredCheckMerger(ctx, q, plan, task, merger); err != nil {
			return err
		}
		resolved, err := (&results.Server{Server: s.Server}).ResolveCheckRows(ctx, q, plan.Issue, caller, check.Reference)
		if err != nil {
			var refusal *apicode.Refused
			if errors.As(err, &refusal) && refusal.Code == apicode.UnknownCheck {
				return core.Errorf(apicode.PlanInput, "task %s names a missing or inaccessible approved Verification check", task.ID)
			}
			return err
		}
		if previous != nil && previous.ID == plan.ID && previous.Document != nil && *previous.Document == *plan.Document {
			if prior := previous.TaskByKey(task.TaskKey()); prior != nil && prior.Check != nil &&
				prior.Check.Artifact == resolved.ArtifactID && prior.Check.Reference == check.Reference && prior.Check.Merger == check.Merger {
				task.Check = prior.Check
				continue
			}
		}
		if resolved.ApprovedDocumentVersion == 0 || docs.CarriesCICheck(resolved.Attributes) ||
			checkkit.ReadsTheLiveDeploy(displaymodel.CheckBlock{Subject: resolved.Attributes.Subject, When: resolved.Attributes.When}) ||
			resolved.Attributes.When != checkkit.CheckWhenAfterMerge && resolved.Attributes.When != checkkit.CheckWhenDefaultBranch {
			return core.Errorf(apicode.PlanInput, "task %s needs an approved ordinary post-merge Verification check", task.ID)
		}
		check.Artifact = resolved.ArtifactID
		check.ApprovedVersion = resolved.ApprovedDocumentVersion
		check.BlockVersion = resolved.Version
		check.Words = resolved.SHA256
		check.Repository = resolved.Attributes.CIRepo
	}
	return nil
}

func matchAuthoredCheckMerger(ctx context.Context, q core.Queryer, plan *workflowstore.Plan, task *workflowstore.PlanTask, merger workflowstore.PlanTask) error {
	found := false
	for _, candidate := range plan.Tasks {
		direct := task.Needs != nil && slices.Contains(*task.Needs, candidate.ID) ||
			slices.ContainsFunc(task.QualifiedNeeds, func(need report.TaskNeed) bool {
				return need.Issue == plan.Issue && need.TaskKey == candidate.TaskKey()
			})
		if !direct || candidate.MergeOf == "" {
			continue
		}
		if candidate.TaskKey() != merger.TaskKey() {
			return core.Errorf(apicode.PlanInput, "task %s needs exactly one named merger for its check", task.ID)
		}
		found = true
	}
	for _, need := range task.QualifiedNeeds {
		if need.Issue == plan.Issue || need.TaskKey == "" {
			continue
		}
		outside, err := workflowstore.NewestPlan(ctx, q, need.Issue)
		if err != nil {
			return err
		}
		if candidate := outside.TaskByKey(need.TaskKey); candidate != nil && candidate.MergeOf != "" {
			return core.Errorf(apicode.PlanInput, "task %s needs exactly one named merger for its check", task.ID)
		}
	}
	if !found {
		return core.Errorf(apicode.PlanInput, "task %s must name %s in needs", task.ID, merger.ID)
	}
	return nil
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
		MergeMode:           held.MergeMode,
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
