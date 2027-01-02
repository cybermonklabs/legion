package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OwnSubjectEvents answers each of events, an event of an issue or of a project, under its id as the event lists answer it to a
// reader who sees the public projects and the event's own, and no private one beside it. It leaves out an event that the lists
// withhold from that reader, an event stored for readers of every project while that reader does not see every one, and an event whose
// stored text the lists can never read. A payload keeps its members for the listener alone (contracts.ListenerFields), without what they
// say of a hidden project, and an ask's has no count of the items that name it, since the lists count those again for each reader. A read
// that fails fails the whole answer.
//
// Two kinds of event stored for readers of every project go by what they name instead. A role.undelivered is told where its event is of
// no project hidden from that reader. The merge bot's group is told where that reader may see each pull request in it, and the lists go
// by the mark alone: once the row policies filter them, they withhold every group from who does not see every project. The mark is set
// when the event is stored, and only this answer, which is made as the message leaves, can ask about the pull requests. The difference is
// meant, since the event store has no other source of the groups than these messages.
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
	everyProject, err := s.eventsForReadersOfEveryProject(ctx, page, viewer)
	if err != nil {
		return nil, err
	}
	var unread error
	seesEveryProject := sync.OnceValue(func() bool {
		var misses bool
		misses, unread = MissesProject(ctx, s.Deps.Store.Pool, viewer)
		return unread == nil && !misses
	})
	err = s.projectEventPage(ctx, page, viewer, viewer, seesEveryProject)
	page = slices.DeleteFunc(page, func(event model.Event) bool {
		return event.Type == contracts.DispatchWithheldEvent || slices.Contains(everyProject, event.ID) && !seesEveryProject()
	})
	if err := errors.Join(err, unread); err != nil {
		return nil, err
	}
	if err := leaveOutReferenceCounts(page); err != nil {
		return nil, err
	}
	return page, s.hideEventOrigins(ctx, page, viewer)
}

func (s *Server) eventsForReadersOfEveryProject(ctx context.Context, page []model.Event, viewer model.Viewer) ([]int64, error) {
	ids := make([]int64, 0, len(page))
	for _, event := range page {
		ids = append(ids, event.ID)
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `select id from events
		where id = any($1) and $2 = any(target_project_keys || copied_project_keys) and type <> $3`, ids, store.EveryProjectTarget, model.RoleUndeliveredEventType)
	if err != nil {
		return nil, fmt.Errorf("read which events are for readers of every project: %w", err)
	}
	marked, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read which events are for readers of every project: %w", err)
	}
	groups := map[int64][]delivery.PullRequestKey{}
	for _, event := range page {
		if event.Type != model.GroupRecordedEventType || !slices.Contains(marked, event.ID) {
			continue
		}
		if groups[event.ID], err = pullRequestsOfGroup(event); err != nil {
			return nil, fmt.Errorf("read the pull requests of the group of event %d: %w", event.ID, err)
		}
	}
	seen, err := s.pullRequestsSeenBy(ctx, viewer, slices.Concat(slices.Collect(maps.Values(groups))...))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(marked, func(id int64) bool {
		pulls, group := groups[id]
		return group && !slices.ContainsFunc(pulls, func(pull delivery.PullRequestKey) bool { return !seen[pull] })
	}), nil
}

func pullRequestsOfGroup(event model.Event) (pulls []delivery.PullRequestKey, err error) {
	stored, _ := event.Payload.(json.RawMessage)
	var group model.GroupRecordedPayload
	if err := json.Unmarshal(stored, &group); err != nil {
		return nil, err
	}
	name := func(numbers ...int) {
		for _, number := range numbers {
			if number != 0 {
				pulls = append(pulls, delivery.PullRequestKey{Repo: group.Repo, Number: number})
			}
		}
	}
	for _, member := range group.Members {
		name(member.Number, member.Lower)
	}
	for _, wait := range group.Waits {
		name(wait.Number, wait.Behind)
	}
	return pulls, nil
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
	if event.Type == model.GroupRecordedEventType {
		if _, err := pullRequestsOfGroup(event); err != nil {
			return err
		}
	}
	var page eventPage
	if err := page.add(&event, viewer); err != nil {
		return err
	}
	for _, cut := range page.cuts {
		_, sessionsUnread := SessionsNamedIn(page.cuts)
		_, resultsUnread := cut.results()
		_, referencesUnread := cut.references()
		if err := errors.Join(sessionsUnread, resultsUnread, referencesUnread); err != nil {
			return err
		}
		if err := cut.apply(viewer, func() bool { return false }, EventNames{}); err != nil {
			return err
		}
	}
	return nil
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
