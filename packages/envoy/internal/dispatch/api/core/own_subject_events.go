package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// OwnSubjectEvents answers each of events, an event of an issue or of a project, under its id as the event lists answer it to a
// reader who sees the public projects and the event's own, and no private one beside it. It leaves out an event that the lists
// withhold from that reader, a role.undelivered whose event is of a project hidden from them or does not say its projects, and an
// event whose stored text the lists can never read. A payload keeps its members for the listener alone (contracts.ListenerFields),
// without what they say of a hidden project, and an ask's has no count of the items that name it, since the lists count those again
// for each reader. A read that fails fails the whole answer.
func (s *Server) OwnSubjectEvents(ctx context.Context, events []model.Event) (map[int64]model.Event, error) {
	public, err := access.RecordedViewer(ctx, s.Database(), model.Actor{})
	if err != nil {
		return nil, err
	}
	const publicProjects = ""
	pages := map[string][]model.Event{}
	for _, event := range events {
		own := event.Project
		if public.Reads(own) {
			own = publicProjects
		}
		pages[own] = append(pages[own], event)
	}
	told := make(map[int64]model.Event, len(events))
	for own, page := range pages {
		viewer := public
		if own != publicProjects {
			viewer.Sees = append(slices.Clone(public.Sees), own)
		}
		page, err := s.ownSubjectPage(ctx, page, viewer)
		if err != nil {
			return nil, err
		}
		for _, event := range page {
			told[event.ID] = event
		}
	}
	return told, nil
}

func (s *Server) ownSubjectPage(ctx context.Context, events []model.Event, viewer model.Viewer) ([]model.Event, error) {
	page := make([]model.Event, 0, len(events))
	for _, event := range events {
		payload, err := json.Marshal(event.Payload)
		event.Payload = json.RawMessage(payload)
		if err == nil {
			err = readsForCut(event, viewer)
		}
		if err != nil {
			s.Log().ErrorContext(ctx, "dispatch: an event has no message on its own subject, since its stored text cannot be read",
				"event_id", event.ID, "event_type", event.Type, "error", err)
			continue
		}
		if !tellsOfHiddenDelivery(event, viewer) {
			page = append(page, event)
		}
	}
	var unread error
	err := s.projectEventPage(ctx, page, viewer, viewer, sync.OnceValue(func() bool {
		var misses bool
		misses, unread = MissesProject(ctx, s.Deps.Store.Pool, viewer)
		return !misses
	}))
	if err := errors.Join(err, unread); err != nil {
		return nil, err
	}
	page = slices.DeleteFunc(page, func(event model.Event) bool { return event.Type == contracts.DispatchWithheldEvent })
	if err := leaveOutReferenceCounts(page); err != nil {
		return nil, err
	}
	return page, s.hideEventOrigins(ctx, page, viewer)
}

func leaveOutReferenceCounts(page []model.Event) error {
	for index := range page {
		stored, _ := page[index].Payload.(json.RawMessage)
		members := model.StoredPayloadMembers(stored)
		if _, counted := members[model.ReferencedByCountKey]; !counted || !askEventKinds[page[index].Type] {
			continue
		}
		delete(members, model.ReferencedByCountKey)
		payload, err := contracts.EncodeInStoredOrder(stored, members)
		if err != nil {
			return fmt.Errorf("leave out how many items name the ask of event %d: %w", page[index].ID, err)
		}
		page[index].Payload = payload
	}
	return nil
}

func readsForCut(event model.Event, viewer model.Viewer) error {
	if _, err := agentsNamedIn(event); err != nil {
		return err
	}
	if event.Type == model.PlanRecordedEventType {
		_, err := decodeRecordedPlan(&event)
		return err
	}
	if contracts.IsDispatchChildEvent(event.Type) {
		_, err := withholdHiddenChild(&event, viewer.Reads)
		return err
	}
	cut, cuttable, err := EventCutOf(&event)
	if err != nil || !cuttable {
		return err
	}
	_, sessionsUnread := SessionsNamedIn([]EventCut{cut})
	_, resultsUnread := cut.results()
	_, referencesUnread := cut.references()
	if err := errors.Join(sessionsUnread, resultsUnread, referencesUnread); err != nil {
		return err
	}
	return cut.apply(viewer, func() bool { return false }, EventNames{})
}

func tellsOfHiddenDelivery(event model.Event, viewer model.Viewer) bool {
	if event.Type != model.RoleUndeliveredEventType {
		return false
	}
	var projects []string
	err := json.Unmarshal(model.StoredPayloadMembers(event.Payload)[contracts.UndeliveredProjectsField], &projects)
	return err != nil || len(projects) == 0 || slices.ContainsFunc(projects, func(project string) bool { return !viewer.Reads(project) })
}

type authored struct {
	Actor   model.Actor     `json:"actor"`
	Payload json.RawMessage `json:"payload"`
}

func agentsNamedIn(event model.Event) (contracts.DispatchAgents, error) {
	payload, _ := event.Payload.(json.RawMessage)
	text, err := json.Marshal(authored{event.Actor, payload})
	if err != nil {
		return contracts.DispatchAgents{}, err
	}
	return contracts.FindDispatchAgents(text)
}

func (s *Server) hideEventOrigins(ctx context.Context, page []model.Event, viewer model.Viewer) error {
	named := make([]contracts.DispatchAgents, len(page))
	var placed []contracts.DispatchWorkflowActor
	for index, event := range page {
		var err error
		if named[index], err = agentsNamedIn(event); err != nil {
			return fmt.Errorf("read the agents that event %d names: %w", event.ID, err)
		}
		placed = append(placed, named[index].Placed()...)
	}
	hides, err := s.HiddenAgents(ctx, viewer, placed)
	if err != nil {
		return err
	}
	for index := range page {
		var shown authored
		if err := json.Unmarshal(named[index].HideOrigins(hides, NamesDaemonTo(viewer)), &shown); err != nil {
			return fmt.Errorf("hide where the agents of event %d work: %w", page[index].ID, err)
		}
		page[index].Actor, page[index].Payload = shown.Actor, shown.Payload
	}
	return nil
}
