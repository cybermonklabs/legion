package core

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	// ProjectControllerChangedEvent is the type of the event of a change of which session controls a project.
	ProjectControllerChangedEvent = "project.controller_changed"
	// AgentMarkEvent is the type of the event of a person's own mark on an agent.
	AgentMarkEvent = "user_agent_state.updated"
)

func (s *Server) EventSeesUnknownReplySource(ctx context.Context, viewer model.Viewer) func() bool {
	return sync.OnceValue(func() bool {
		if !viewer.Open {
			return false
		}
		var all bool
		err := s.Deps.System.Pool.QueryRow(asof.WithoutCut(ctx), `select `+access.EveryProjectClause("$1"), access.VisibilityArgument(viewer)).Scan(&all)
		return err == nil && all
	})
}

func (s *Server) projectEventPage(ctx context.Context, events []model.Event, viewer model.Viewer) error {
	sight, err := s.ReadEventSight(ctx, viewer, events)
	if err != nil {
		return err
	}
	var plans []recordedPlan
	for i := range events {
		if _, err := sight.Project(&events[i]); err != nil {
			return err
		}
		if events[i].Type != model.PlanRecordedEventType {
			continue
		}
		plan, err := decodeRecordedPlan(&events[i])
		if err != nil {
			return err
		}
		plans = append(plans, plan)
	}
	_, err = s.projectRecordedPlans(ctx, plans, viewer)
	return err
}

// ProjectRelayedEvents takes out of events, which the relay reads once for every subscriber, what viewer does not see, counts again for
// who what refers to each question, and reports which of the events that changed.
func (s *Server) ProjectRelayedEvents(ctx context.Context, who model.Actor, viewer model.Viewer, events []model.Event) ([]bool, error) {
	ctx = store.WithViewer(WithHeldViewer(ctx, viewer), storeViewerOf(viewer))
	relayed := slices.Clone(events)
	if err := s.countAskReferences(ctx, who, events); err != nil {
		return nil, err
	}
	if err := s.filterEventThreadLogins(ctx, events); err != nil {
		return nil, err
	}
	if err := s.projectEventPage(ctx, events, viewer); err != nil {
		return nil, err
	}
	changed := make([]bool, len(events))
	for index := range events {
		changed[index] = !reflect.DeepEqual(events[index], relayed[index])
	}
	return changed, nil
}

func (s *Server) countAskReferences(ctx context.Context, who model.Actor, events []model.Event) error {
	asked := map[int]string{}
	for index, event := range events {
		if !askEventKinds[event.Type] {
			continue
		}
		payload, ok := event.Payload.(json.RawMessage)
		if !ok {
			return fmt.Errorf("count the references of event %d: %w", event.ID, errEventPayloadNotJSON)
		}
		var ask struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(payload, &ask); err != nil {
			return fmt.Errorf("count the references of event %d: %w", event.ID, err)
		}
		asked[index] = ask.ID
	}
	if len(asked) == 0 {
		return nil
	}
	batch, counts := &pgx.Batch{}, map[string]int{}
	if err := refs.QueueAskBacklinkCounts(ctx, batch, who, slices.Compact(slices.Sorted(maps.Values(asked))), counts); err != nil {
		return err
	}
	if err := s.Deps.Store.Pool.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("count the references of the events' questions: %w", err)
	}
	for index, ask := range asked {
		counted, err := rewriteTopLevelMember(events[index].Payload.(json.RawMessage), model.ReferencedByCountKey, func([]byte) ([]byte, error) {
			return strconv.AppendInt(nil, int64(counts[ask]), 10), nil
		})
		if err != nil {
			return fmt.Errorf("count the references of event %d: %w", events[index].ID, err)
		}
		events[index].Payload = json.RawMessage(counted)
	}
	return nil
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
