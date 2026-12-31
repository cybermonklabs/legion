package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/frameprojects"
)

// CutEventNames takes out of the events of a list what its reader does not see of the things that they name: agents, references,
// deliveries, reply quotes and check results. The listener's cut of a session's messages decides each of them, with one difference:
// the list judges every agent it names, where the listener shows a session no other agent that it cannot place.
// Which events the list holds is its statement's to say (EventLogSightSQL).
func (s *Server) CutEventNames(ctx context.Context, events []model.Event) error {
	viewer, held := ViewerFrom(ctx)
	if !held {
		return nil
	}
	return s.cutEventNames(ctx, events, viewer, viewer)
}

func (s *Server) cutEventNames(ctx context.Context, events []model.Event, viewer, planViewer model.Viewer) error {
	readers := map[bool]model.Viewer{false: viewer, true: planViewer}
	texts := make(map[int]map[string]json.RawMessage, len(events))
	for index := range events {
		if access.SeesEveryRow(readers[events[index].Type == model.PlanRecordedEventType]) {
			continue
		}
		text, err := eventText(events[index])
		if err != nil {
			return fmt.Errorf("read what event %d names: %w", events[index].ID, err)
		}
		texts[index] = text
	}
	if len(texts) == 0 {
		return nil
	}
	seesEveryProject := s.EventSeesUnknownReplySource(ctx, viewer)
	cut := func(index int, text map[string]json.RawMessage, seesSession func(string) bool) (bool, error) {
		reader := readers[events[index].Type == model.PlanRecordedEventType]
		changed, err := frameprojects.CutEvent(text, frameprojects.Reader{
			Session:           viewer.Session,
			SeesSession:       seesSession,
			Sees:              func(project string) bool { return slices.Contains(reader.Sees, project) },
			SeesUnplaced:      seesEveryProject,
			SeesUnknownQuote:  seesEveryProject,
			SeesCutReferences: seesEveryProject,
			KeepsUnsourced:    true,
		})
		if err != nil {
			return false, fmt.Errorf("cut what event %d names: %w", events[index].ID, err)
		}
		return changed, nil
	}
	named := map[string]bool{}
	for index, text := range texts {
		asked := map[string]json.RawMessage{"type": text["type"], "project": text["project"], "actor": text["actor"], "payload": text["payload"]}
		if _, err := cut(index, asked, func(session string) bool {
			named[session] = true
			return true
		}); err != nil {
			return err
		}
	}
	sessions := make([]string, 0, len(named))
	for session := range named {
		sessions = append(sessions, session)
	}
	seen, err := s.ProjectVisibleSessions(ctx, s.Database(), sessions, viewer)
	if err != nil {
		return err
	}
	results, err := readableResultRoles(ctx, s.Deps.Store.Pool, viewer, events)
	if err != nil {
		return err
	}
	for index, text := range texts {
		actor := text["actor"]
		changed, err := cut(index, text, func(session string) bool { return seen[session] })
		if err != nil {
			return err
		}
		resultsHidden, err := hideCheckResults(events[index].Type, text, results)
		if err != nil {
			return fmt.Errorf("hide the results that event %d names: %w", events[index].ID, err)
		}
		if !changed && !resultsHidden {
			continue
		}
		events[index].Payload = text["payload"]
		if !bytes.Equal(actor, text["actor"]) {
			events[index].Actor = model.Actor{}
			if err := json.Unmarshal(text["actor"], &events[index].Actor); err != nil {
				return fmt.Errorf("decode the shown actor of event %d: %w", events[index].ID, err)
			}
		}
	}
	return nil
}

func eventText(event model.Event) (map[string]json.RawMessage, error) {
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return nil, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	text := map[string]json.RawMessage{"payload": payload}
	for member, value := range map[string]any{"type": event.Type, "project": event.Project, "actor": event.Actor} {
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		text[member] = encoded
	}
	return text, nil
}

func hideCheckResults(kind string, text map[string]json.RawMessage, roles map[string]string) (bool, error) {
	if kind != model.CheckStateChangedEventType {
		return false, nil
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(text["payload"], &payload); err != nil {
		return false, err
	}
	hidden, err := contracts.KeepDispatchCheckResults(payload, func(_ int, id string) (string, bool) {
		if strings.HasPrefix(id, CiResultIDPrefix) {
			return ciResultRole, true
		}
		role, readable := roles[id]
		return role, readable
	})
	if err != nil || !hidden {
		return false, err
	}
	text["payload"], err = contracts.EncodeInStoredOrder(text["payload"], payload)
	return true, err
}

func readableResultRoles(ctx context.Context, q store.Queryer, viewer model.Viewer, events []model.Event) (map[string]string, error) {
	var ids []string
	for _, event := range events {
		if event.Type != model.CheckStateChangedEventType {
			continue
		}
		var state struct {
			Results []string `json:"results"`
		}
		if err := json.Unmarshal(event.Payload.(json.RawMessage), &state); err != nil {
			return nil, fmt.Errorf("decode the results that event %d names: %w", event.ID, err)
		}
		for _, id := range state.Results {
			if apiform.CanonicalUUID(id) {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select r.id::text, r.role from check_results r where r.id = any($1::uuid[]) and `+access.ResultClause("r", "$2"),
		ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read the results that decide a check's state: %w", err)
	}
	roles := make(map[string]string, len(ids))
	var id, role string
	if _, err := pgx.ForEachRow(rows, []any{&id, &role}, func() error {
		roles[id] = role
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the results that decide a check's state: %w", err)
	}
	return roles, nil
}
