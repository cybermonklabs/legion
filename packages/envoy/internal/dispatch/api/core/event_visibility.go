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
		defer AuthTimeOf(ctx).Span()()
		var all bool
		err := s.Deps.Store.Pool.QueryRow(asof.WithoutCut(ctx), `select `+access.EveryProjectClause("$1"), access.VisibilityArgument(viewer)).Scan(&all)
		return err == nil && all
	})
}

func (s *Server) projectEventPage(ctx context.Context, events []model.Event, viewer, planViewer model.Viewer) error {
	seesUnknownReplySource := s.EventSeesUnknownReplySource(ctx, viewer)
	hides, hidesInPlans := !access.SeesEveryRow(viewer), !access.SeesEveryRow(planViewer)
	var plans []recordedPlan
	for i := range events {
		switch isPlan := events[i].Type == model.PlanRecordedEventType; {
		case isPlan && hidesInPlans:
			hideWorkflowEventActor(&events[i], planViewer)
			plan, err := decodeRecordedPlan(&events[i])
			if err != nil {
				return err
			}
			plans = append(plans, plan)
		case !isPlan && hides:
			if _, err := s.ProjectEventRelationships(ctx, &events[i], viewer, seesUnknownReplySource); err != nil {
				return err
			}
		}
	}
	_, err := s.projectRecordedPlans(ctx, plans, planViewer)
	return err
}

func (s *Server) ProjectEventRelationships(ctx context.Context, event *model.Event, viewer model.Viewer, seesUnknownReplySource func() bool) (bool, error) {
	actorHidden := hideWorkflowEventActor(event, viewer)
	if event.Type == model.PlanRecordedEventType {
		payloadChanged, err := s.projectRecordedPlan(ctx, event, viewer)
		return actorHidden || payloadChanged, err
	}
	if contracts.IsDispatchChildEvent(event.Type) {
		hidden := projectChildEventParent(event, viewer)
		if event.Type == contracts.DispatchChildRemoved {
			return projectRemovalAncestors(event, viewer, hidden)
		}
		return hidden, nil
	}
	projection := contracts.ProjectableDispatchRelationships(event.Type)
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

func dropIssueEligibility(events []model.Event) error {
	for index := range events {
		event := &events[index]
		if !contracts.IsDispatchIssueEvent(event.Type) || event.Type == model.IssueEligibilityChangedEventType {
			continue
		}
		payload, ok := event.Payload.(json.RawMessage)
		if !ok {
			return fmt.Errorf("event %d has no JSON payload to project", event.ID)
		}
		kept, err := withoutIssueEligibility(payload)
		if err != nil {
			return fmt.Errorf("project event %d: %w", event.ID, err)
		}
		event.Payload = json.RawMessage(kept)
	}
	return nil
}

func (s *Server) projectRecordedPlan(ctx context.Context, event *model.Event, viewer model.Viewer) (bool, error) {
	plan, err := decodeRecordedPlan(event)
	if err != nil {
		return false, err
	}
	return s.projectRecordedPlans(ctx, []recordedPlan{plan}, viewer)
}

func (s *Server) projectRecordedPlans(ctx context.Context, plans []recordedPlan, viewer model.Viewer) (bool, error) {
	var tasks []*workflowstore.PlanTask
	for _, plan := range plans {
		for i := range plan.definitions {
			tasks = append(tasks, &plan.definitions[i])
		}
	}
	changed, err := RedactVisiblePlanReferences(WithHeldViewer(asof.WithoutCut(ctx), viewer), s.Deps.Store.Pool, tasks)
	if err != nil || !changed {
		return false, err
	}
	for _, plan := range plans {
		if err := plan.writeBack(); err != nil {
			return false, err
		}
	}
	return true, nil
}

type recordedPlan struct {
	event               *model.Event
	payload             json.RawMessage
	record              map[string]json.RawMessage
	tasks               []json.RawMessage
	before, definitions []workflowstore.PlanTask
}

func decodeRecordedPlan(event *model.Event) (recordedPlan, error) {
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return recordedPlan{}, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	plan := recordedPlan{event: event, payload: payload}
	if err := json.Unmarshal(payload, &plan.record); err != nil {
		return recordedPlan{}, fmt.Errorf("decode plan event %d: %w", event.ID, err)
	}
	if plan.record["tasks"] == nil {
		return plan, nil
	}
	if err := json.Unmarshal(plan.record["tasks"], &plan.tasks); err != nil {
		return recordedPlan{}, fmt.Errorf("decode tasks of plan event %d: %w", event.ID, err)
	}
	plan.definitions = make([]workflowstore.PlanTask, len(plan.tasks))
	for i, raw := range plan.tasks {
		if err := json.Unmarshal(raw, &plan.definitions[i]); err != nil {
			return recordedPlan{}, fmt.Errorf("decode a task of plan event %d: %w", event.ID, err)
		}
	}
	plan.before = slices.Clone(plan.definitions)
	return plan, nil
}

func (plan recordedPlan) writeBack() error {
	changed := false
	for i, task := range plan.definitions {
		prior := plan.before[i]
		changedNeeds := task.Needs != nil && len(*task.Needs) != len(*prior.Needs)
		changedChild := prior.ChildIssue != task.ChildIssue
		changedQualified := len(prior.QualifiedNeeds) != len(task.QualifiedNeeds)
		changedInputs := len(prior.DependencyInputs) != len(task.DependencyInputs)
		if !changedNeeds && !changedChild && !changedQualified && !changedInputs {
			continue
		}
		changed = true
		var fields map[string]json.RawMessage
		err := json.Unmarshal(plan.tasks[i], &fields)
		if err != nil {
			return err
		}
		if changedNeeds {
			if fields["needs"], err = contracts.RetainDispatchPlanList(fields["needs"], *task.Needs); err != nil {
				return err
			}
		}
		if changedChild {
			delete(fields, "child_issue")
		}
		if changedQualified {
			if err := retainPlanEventList(fields, "qualified_needs", task.QualifiedNeeds); err != nil {
				return err
			}
		}
		if changedInputs {
			if err := retainPlanEventList(fields, "dependency_inputs", task.DependencyInputs); err != nil {
				return err
			}
		}
		if plan.tasks[i], err = contracts.EncodeInStoredOrder(plan.tasks[i], fields); err != nil {
			return err
		}
	}
	if !changed {
		return nil
	}
	var err error
	if plan.record["tasks"], err = json.Marshal(plan.tasks); err != nil {
		return err
	}
	projected, err := contracts.EncodeInStoredOrder(plan.payload, plan.record)
	if err != nil {
		return err
	}
	plan.event.Payload = projected
	return nil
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

func hideWorkflowEventActor(event *model.Event, viewer model.Viewer) bool {
	if !contracts.DispatchWorkflowActorScoped(event.Type) || !hidesDispatchActor(event.Actor, event.Project, func(project string) bool {
		return slices.Contains(viewer.Sees, project)
	}) {
		return false
	}
	event.Actor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
	return true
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

// VisibleActor is actor as the request's caller may see it in a row of the project source: an agent of a
// private project that the caller does not see is shown as Dispatch itself.
func VisibleActor(ctx context.Context, source string, actor model.Actor) model.Actor {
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

func visibleArtifactVersion(ctx context.Context, project string, version model.Version) model.Version {
	version.Authors = VisibleVersionAuthors(ctx, project, version.Authors)
	return version
}

func VisibleArtifactAttribution(ctx context.Context, artifact model.Artifact) model.Artifact {
	if artifact.Project == "" || !ViewerHidesRows(ctx) {
		return artifact
	}
	artifact.CreatedBy = VisibleActor(ctx, artifact.Project, artifact.CreatedBy)
	if artifact.DeletedBy != nil {
		if deletedBy := VisibleActor(ctx, artifact.Project, *artifact.DeletedBy); deletedBy != *artifact.DeletedBy {
			artifact.DeletedBy = &deletedBy
		}
	}
	artifact.Approval = visibleArtifactApproval(ctx, artifact.Project, artifact.Approval)
	var copied bool
	for i, version := range artifact.Versions {
		visible := visibleArtifactVersion(ctx, artifact.Project, version)
		if len(visible.Authors) == len(version.Authors) {
			continue
		}
		if !copied {
			artifact.Versions = slices.Clone(artifact.Versions)
			copied = true
		}
		artifact.Versions[i] = visible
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
		if by := VisibleActor(ctx, source, *approval.By); by != *approval.By {
			approval.By = &by
			changed = true
		}
	}
	if approval.RequestedBy != nil {
		if by := VisibleActor(ctx, source, *approval.RequestedBy); by != *approval.RequestedBy {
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

func projectRemovalAncestors(event *model.Event, viewer model.Viewer, hidden bool) (bool, error) {
	raw, ok := event.Payload.(json.RawMessage)
	if !ok {
		return false, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return false, fmt.Errorf("decode removal %d: %w", event.ID, err)
	}
	chain, hasChain := fields["ancestors"]
	if !hasChain {
		return hidden, nil
	}
	if hidden {
		delete(fields, "ancestors")
	} else {
		var ancestors []string
		if err := json.Unmarshal(chain, &ancestors); err != nil {
			return false, fmt.Errorf("decode removal %d ancestors: %w", event.ID, err)
		}
		count := len(ancestors)
		ancestors = slices.DeleteFunc(ancestors, func(key string) bool {
			project, valid := contracts.IssueProject(key)
			return !valid || !slices.Contains(viewer.Sees, project)
		})
		if len(ancestors) == count {
			return false, nil
		}
		projected, err := json.Marshal(ancestors)
		if err != nil {
			return false, fmt.Errorf("project removal %d ancestors: %w", event.ID, err)
		}
		fields["ancestors"] = projected
	}
	projected, err := json.Marshal(fields)
	if err != nil {
		return false, fmt.Errorf("project removal %d: %w", event.ID, err)
	}
	event.Payload = json.RawMessage(projected)
	return true, nil
}
