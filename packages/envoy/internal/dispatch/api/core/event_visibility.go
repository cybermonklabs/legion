package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) EventSeesUnknownReplySource(ctx context.Context, viewer model.Viewer) func() bool {
	return sync.OnceValue(func() bool {
		var all bool
		err := s.Deps.Store.Pool.QueryRow(asof.WithoutCut(ctx), `select `+access.EveryProjectClause("$1"), access.VisibilityArgument(viewer)).Scan(&all)
		return err == nil && all
	})
}

func (s *Server) ProjectEventRelationships(ctx context.Context, event *model.Event, viewer model.Viewer, seesUnknownReplySource func() bool) (bool, error) {
	actorHidden := hidesWorkflowEventActor(*event, viewer)
	if actorHidden {
		event.Actor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
	}
	if event.Type == model.PlanRecordedEventType {
		payloadChanged, err := s.projectRecordedPlan(ctx, event, viewer)
		return actorHidden || payloadChanged, err
	}
	if contracts.IsDispatchChildEvent(event.Type) {
		return projectChildEventParent(event, viewer), nil
	}
	projection := contracts.ProjectableDispatchEvent(event.Type)
	if !projection.NeedsPayload() {
		return actorHidden, nil
	}
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return false, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
		return actorHidden, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return false, fmt.Errorf("decode event %d: %w", event.ID, err)
	}
	sees := func(project string) bool { return slices.Contains(viewer.Sees, project) }
	projected, err := projection.Apply(payload, fields, event.Project, sees, seesUnknownReplySource)
	if err != nil {
		return false, fmt.Errorf("project event %d: %w", event.ID, err)
	}
	if projected == nil {
		return actorHidden, nil
	}
	event.Payload = projected
	return true, nil
}

func (s *Server) projectRecordedPlan(ctx context.Context, event *model.Event, viewer model.Viewer) (bool, error) {
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return false, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(payload, &record); err != nil {
		return false, fmt.Errorf("decode plan event %d: %w", event.ID, err)
	}
	if record["tasks"] == nil {
		return false, nil
	}
	var tasks []json.RawMessage
	if err := json.Unmarshal(record["tasks"], &tasks); err != nil {
		return false, fmt.Errorf("decode tasks of plan event %d: %w", event.ID, err)
	}
	definitions := make([]workflowstore.PlanTask, len(tasks))
	pointers := make([]*workflowstore.PlanTask, len(tasks))
	for i, raw := range tasks {
		if err := json.Unmarshal(raw, &definitions[i]); err != nil {
			return false, fmt.Errorf("decode a task of plan event %d: %w", event.ID, err)
		}
		pointers[i] = &definitions[i]
	}
	before := slices.Clone(definitions)
	changed, err := RedactVisiblePlanReferences(WithHeldViewer(asof.WithoutCut(ctx), viewer), s.Deps.Store.Pool, pointers)
	if err != nil || !changed {
		return false, err
	}
	for i, task := range definitions {
		prior := before[i]
		changedNeeds := task.Needs != nil && len(*task.Needs) != len(*prior.Needs)
		changedChild := prior.ChildIssue != task.ChildIssue
		changedQualified := len(prior.QualifiedNeeds) != len(task.QualifiedNeeds)
		changedInputs := len(prior.DependencyInputs) != len(task.DependencyInputs)
		if !changedNeeds && !changedChild && !changedQualified && !changedInputs {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(tasks[i], &fields); err != nil {
			return false, err
		}
		if changedNeeds {
			if fields["needs"], err = contracts.RetainDispatchPlanList(fields["needs"], *task.Needs); err != nil {
				return false, err
			}
		}
		if changedChild {
			delete(fields, "child_issue")
		}
		if changedQualified {
			if err := retainPlanEventList(fields, "qualified_needs", task.QualifiedNeeds); err != nil {
				return false, err
			}
		}
		if changedInputs {
			if err := retainPlanEventList(fields, "dependency_inputs", task.DependencyInputs); err != nil {
				return false, err
			}
		}
		if tasks[i], err = contracts.EncodeInStoredOrder(tasks[i], fields); err != nil {
			return false, err
		}
	}
	record["tasks"], err = json.Marshal(tasks)
	if err != nil {
		return false, err
	}
	projected, err := contracts.EncodeInStoredOrder(payload, record)
	if err != nil {
		return false, err
	}
	event.Payload = json.RawMessage(projected)
	return true, nil
}

func retainPlanEventList[T comparable](fields map[string]json.RawMessage, key string, kept []T) error {
	if len(kept) == 0 {
		delete(fields, key)
		return nil
	}
	retained, err := contracts.RetainDispatchPlanList(fields[key], kept)
	if err != nil {
		return err
	}
	fields[key] = retained
	return nil
}

func hidesWorkflowEventActor(event model.Event, viewer model.Viewer) bool {
	if !contracts.DispatchWorkflowActorScoped(event.Type) {
		return false
	}
	return hidesDispatchActor(event.Actor, event.Project, func(project string) bool {
		return slices.Contains(viewer.Sees, project)
	})
}

func hidesDispatchActor(actor model.Actor, source string, sees func(string) bool) bool {
	attribution := contracts.DispatchWorkflowActor{Kind: actor.Kind, ID: actor.ID}
	if actor.Project != nil {
		attribution.Project = *actor.Project
	}
	if actor.Act != nil {
		attribution.ActingSession = actor.Act.Session
	}
	return attribution.HiddenFrom(source, sees)
}

func visibleArtifactActor(ctx context.Context, source string, actor model.Actor) model.Actor {
	if ViewerHidesRows(ctx) && hidesDispatchActor(actor, source, ReferenceSeen(ctx)) {
		return model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
	}
	return actor
}

func VisibleVersionAuthors(ctx context.Context, source string, authors []model.Actor) []model.Actor {
	if source == "" || !ViewerHidesRows(ctx) {
		return authors
	}
	sees := ReferenceSeen(ctx)
	hidden := func(actor model.Actor) bool { return hidesDispatchActor(actor, source, sees) }
	if !slices.ContainsFunc(authors, hidden) {
		return authors
	}
	// The decoder shares author backing arrays between versions.
	return slices.DeleteFunc(slices.Clone(authors), hidden)
}

func VisibleArtifactAttribution(ctx context.Context, artifact model.Artifact) model.Artifact {
	if artifact.Project == "" || !ViewerHidesRows(ctx) {
		return artifact
	}
	artifact.CreatedBy = visibleArtifactActor(ctx, artifact.Project, artifact.CreatedBy)
	if artifact.DeletedBy != nil {
		if deletedBy := visibleArtifactActor(ctx, artifact.Project, *artifact.DeletedBy); deletedBy != *artifact.DeletedBy {
			artifact.DeletedBy = &deletedBy
		}
	}
	artifact.Approval = visibleArtifactApproval(ctx, artifact.Project, artifact.Approval)
	var copied bool
	for i, version := range artifact.Versions {
		authors := VisibleVersionAuthors(ctx, artifact.Project, version.Authors)
		if len(authors) == len(version.Authors) {
			continue
		}
		if !copied {
			artifact.Versions = slices.Clone(artifact.Versions)
			copied = true
		}
		artifact.Versions[i].Authors = authors
	}
	return artifact
}

func visibleArtifactApproval(ctx context.Context, source string, stored *model.ArtifactApproval) *model.ArtifactApproval {
	if stored == nil || !ViewerHidesRows(ctx) {
		return stored
	}
	approval := *stored
	changed := false
	if approval.By != nil {
		if by := visibleArtifactActor(ctx, source, *approval.By); by != *approval.By {
			approval.By = &by
			changed = true
		}
	}
	if approval.RequestedBy != nil {
		if by := visibleArtifactActor(ctx, source, *approval.RequestedBy); by != *approval.RequestedBy {
			approval.RequestedBy = &by
			changed = true
		}
	}
	if !changed {
		return stored
	}
	return &approval
}

func projectChildEventParent(event *model.Event, viewer model.Viewer) bool {
	project := event.Project
	if project == "" {
		if event.IssueKey == nil {
			return false
		}
		project, _ = contracts.IssueProject(*event.IssueKey)
	}
	if slices.Contains(viewer.Sees, project) {
		return false
	}
	event.IssueKey, event.Project = nil, ""
	return true
}
