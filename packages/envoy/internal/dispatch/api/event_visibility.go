package api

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

func (s *server) eventSeesUnknownReplySource(ctx context.Context, viewer model.Viewer) func() bool {
	return sync.OnceValue(func() bool {
		var all bool
		err := s.deps.Store.Pool.QueryRow(asof.WithoutCut(ctx), `select `+access.EveryProjectClause("$1"), access.VisibilityArgument(viewer)).Scan(&all)
		return err == nil && all
	})
}

func (s *server) projectEventRelationships(ctx context.Context, event *model.Event, viewer model.Viewer, seesUnknownReplySource func() bool) (bool, error) {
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
	projected, err := projection.Apply(fields, sees, seesUnknownReplySource)
	if err != nil {
		return false, fmt.Errorf("project event %d: %w", event.ID, err)
	}
	if projected == nil {
		return actorHidden, nil
	}
	event.Payload = projected
	return true, nil
}

func (s *server) projectRecordedPlan(ctx context.Context, event *model.Event, viewer model.Viewer) (bool, error) {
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
	var tasks []map[string]json.RawMessage
	if err := json.Unmarshal(record["tasks"], &tasks); err != nil {
		return false, fmt.Errorf("decode tasks of plan event %d: %w", event.ID, err)
	}
	definitions := make([]workflowstore.PlanTask, len(tasks))
	pointers := make([]*workflowstore.PlanTask, len(tasks))
	for i, fields := range tasks {
		encoded, err := json.Marshal(fields)
		if err != nil {
			return false, err
		}
		if err := json.Unmarshal(encoded, &definitions[i]); err != nil {
			return false, fmt.Errorf("decode a task of plan event %d: %w", event.ID, err)
		}
		pointers[i] = &definitions[i]
	}
	changed, err := redactVisiblePlanReferences(withHeldViewer(asof.WithoutCut(ctx), viewer), s.deps.Store.Pool, pointers)
	if err != nil || !changed {
		return false, err
	}
	keys := []string{"needs", "qualified_needs", "child_issue", "dependency_inputs"}
	for i, task := range definitions {
		if tasks[i] == nil {
			continue
		}
		encoded, err := json.Marshal(task)
		if err != nil {
			return false, err
		}
		var projected map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &projected); err != nil {
			return false, err
		}
		for _, key := range keys {
			if field, present := projected[key]; present {
				tasks[i][key] = field
			} else {
				delete(tasks[i], key)
			}
		}
	}
	record["tasks"], err = json.Marshal(tasks)
	if err != nil {
		return false, err
	}
	projected, err := json.Marshal(record)
	if err != nil {
		return false, err
	}
	event.Payload = json.RawMessage(projected)
	return true, nil
}

func hidesWorkflowEventActor(event model.Event, viewer model.Viewer) bool {
	if !contracts.DispatchWorkflowActorScoped(event.Type) {
		return false
	}
	actor := contracts.DispatchWorkflowActor{Kind: event.Actor.Kind, ID: event.Actor.ID}
	if event.Actor.Project != nil {
		actor.Project = *event.Actor.Project
	}
	if event.Actor.Act != nil {
		actor.ActingSession = event.Actor.Act.Session
	}
	return actor.HiddenFrom(event.Project, func(project string) bool {
		return slices.Contains(viewer.Sees, project)
	})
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
