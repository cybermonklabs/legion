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
	if access.SeesEveryRow(viewer) && access.SeesEveryRow(planViewer) {
		return nil
	}
	var cuts []eventCut
	var plans []recordedPlan
	for i := range events {
		event, reader := &events[i], viewer
		isPlan := event.Type == model.PlanRecordedEventType
		if isPlan {
			reader = planViewer
		}
		if access.SeesEveryRow(reader) {
			continue
		}
		sees := func(project string) bool { return slices.Contains(reader.Sees, project) }
		hideWorkflowEventActor(event, reader)
		switch {
		case isPlan:
			plan, err := decodeRecordedPlan(event)
			if err != nil {
				return err
			}
			plans = append(plans, plan)
		case contracts.IsDispatchChildEvent(event.Type):
			withheld, err := withholdHiddenChild(event, sees)
			if err != nil {
				return err
			}
			if !withheld {
				projectChildEventParent(event, reader)
			}
		default:
			cut, cuttable, err := eventCutOf(event)
			if err != nil {
				return err
			}
			if cuttable {
				cuts = append(cuts, cut)
			}
		}
	}
	if err := s.cutEventPayloads(ctx, viewer, cuts); err != nil {
		return err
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
		return projectChildEventParent(event, viewer), nil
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

func visibleArtifactVersion(ctx context.Context, project string, version model.Version) model.Version {
	version.Authors = VisibleVersionAuthors(ctx, project, version.Authors)
	return version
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

// WithheldEventActor is the actor of every row that stands for an event its reader may not see.
var WithheldEventActor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}

// withholdHiddenChild leaves of a child event its place in the parent's list alone, for a reader who may not see the child. A reader of
// that list, such as Legion's daemon, refuses a gap in its numbers.
func withholdHiddenChild(event *model.Event, sees func(project string) bool) (bool, error) {
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return false, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	var child struct {
		Key string `json:"child_key"`
	}
	if err := json.Unmarshal(payload, &child); err != nil {
		return false, fmt.Errorf("decode the child of event %d: %w", event.ID, err)
	}
	if project, named := contracts.IssueProject(child.Key); named && sees(project) {
		return false, nil
	}
	*event = model.Event{
		ID: event.ID, IssueKey: event.IssueKey, Project: event.Project, Seq: event.Seq, Type: contracts.DispatchWithheldEvent,
		Actor: WithheldEventActor, CreatedAt: event.CreatedAt, Payload: json.RawMessage(`{}`),
	}
	return true, nil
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
