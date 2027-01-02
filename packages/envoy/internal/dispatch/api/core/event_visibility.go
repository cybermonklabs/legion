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
		misses, err := MissesProject(asof.WithoutCut(ctx), s.Deps.Store.Pool, viewer)
		return err == nil && !misses
	})
}

func (s *Server) projectEventPage(ctx context.Context, events []model.Event, viewer, planViewer model.Viewer, seesEveryProject func() bool) error {
	if access.SeesEveryRow(viewer) && access.SeesEveryRow(planViewer) {
		return nil
	}
	var page eventPage
	for i := range events {
		event, reader := &events[i], viewer
		if event.Type == model.PlanRecordedEventType {
			reader = planViewer
		}
		if access.SeesEveryRow(reader) {
			continue
		}
		if err := page.add(event, reader); err != nil {
			return err
		}
	}
	if err := s.cutEventPayloads(ctx, viewer, page.cuts, seesEveryProject); err != nil {
		return err
	}
	_, err := s.projectRecordedPlans(ctx, page.plans, planViewer)
	return err
}

type eventPage struct {
	cuts  []EventCut
	plans []recordedPlan
}

func (p *eventPage) add(event *model.Event, reader model.Viewer) error {
	hideWorkflowEventActor(event, reader)
	switch {
	case !ReadsReceipt(reader, *event):
		withhold(event)
	case event.Type == model.PlanRecordedEventType:
		plan, err := decodeRecordedPlan(event)
		if err != nil {
			return err
		}
		p.plans = append(p.plans, plan)
	case contracts.IsDispatchChildEvent(event.Type):
		withheld, err := withholdHiddenChild(event, func(project string) bool { return slices.Contains(reader.Sees, project) })
		if err != nil {
			return err
		}
		if !withheld {
			projectChildEventParent(event, reader)
		}
	default:
		cut, cuttable, err := EventCutOf(event)
		if err != nil {
			return err
		}
		if cuttable {
			p.cuts = append(p.cuts, cut)
		}
	}
	return nil
}

func (s *Server) ProjectEventRelationships(ctx context.Context, event *model.Event, viewer model.Viewer, seesUnknownReplySource func() bool,
	names EventNames,
) (bool, error) {
	actorHidden := hideWorkflowEventActor(event, viewer)
	if event.Type == model.PlanRecordedEventType {
		payloadChanged, err := s.projectRecordedPlan(ctx, event, viewer)
		return actorHidden || payloadChanged, err
	}
	if contracts.IsDispatchChildEvent(event.Type) {
		return projectChildEventParent(event, viewer), nil
	}
	cut, cuttable, err := EventCutOf(event)
	if err != nil || !cuttable {
		return actorHidden, err
	}
	if err := cut.apply(viewer, seesUnknownReplySource, names); err != nil {
		return false, fmt.Errorf("project event %d: %w", event.ID, err)
	}
	shown, _ := event.Payload.(json.RawMessage)
	return actorHidden || !bytes.Equal(shown, cut.stored), nil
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
		tasks = append(tasks, plan.References()...)
	}
	changed, err := RedactVisiblePlanReferences(WithHeldViewer(asof.WithoutCut(ctx), viewer), s.Deps.Store.Pool, tasks)
	if err != nil || !changed {
		return false, err
	}
	for _, plan := range plans {
		projected, err := plan.Projected()
		if err != nil {
			return false, err
		}
		plan.Event.Payload = projected
	}
	return true, nil
}
