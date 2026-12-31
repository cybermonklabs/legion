package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/frameprojects"
)

type eventCut struct {
	event   *model.Event
	stored  json.RawMessage
	payload map[string]json.RawMessage
}

func eventCutOf(event *model.Event) (cut eventCut, cuttable bool, err error) {
	stored, ok := event.Payload.(json.RawMessage)
	if !ok {
		return eventCut{}, false, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(stored), []byte("{")) {
		return eventCut{}, false, nil
	}
	cut = eventCut{event: event, stored: stored}
	if err := json.Unmarshal(stored, &cut.payload); err != nil {
		return eventCut{}, false, fmt.Errorf("decode event %d: %w", event.ID, err)
	}
	return cut, true, nil
}

func (cut eventCut) text(field string) (value string) {
	_ = json.Unmarshal(cut.payload[field], &value)
	return value
}

// cutEventPayloads takes out of each event of a list what it names that viewer may not see: references, quotes, check results, and
// the agents beside its authors. It judges no event as a whole, and leaves the authors as they are.
func (s *Server) cutEventPayloads(ctx context.Context, viewer model.Viewer, cuts []eventCut) error {
	results, err := s.readableResultRoles(ctx, viewer, cuts)
	if err != nil {
		return err
	}
	sessions, err := s.sessionsBesideAuthors(ctx, viewer, cuts)
	if err != nil {
		return err
	}
	seesSession := func(session string) bool { return sessions[session] }
	sees := func(project string) bool { return slices.Contains(viewer.Sees, project) }
	seesEveryProject := s.EventSeesUnknownReplySource(ctx, viewer)
	for _, cut := range cuts {
		if err := cut.apply(sees, seesSession, seesEveryProject, results); err != nil {
			return fmt.Errorf("cut what event %d names: %w", cut.event.ID, err)
		}
	}
	return nil
}

func (s *Server) sessionsBesideAuthors(ctx context.Context, viewer model.Viewer, cuts []eventCut) (map[string]bool, error) {
	named := map[string]bool{}
	for _, cut := range cuts {
		if _, err := frameprojects.HideSessions(cut.event.Type, cut.payload, func(string) bool { return true }, func(session string) bool {
			named[session] = true
			return true
		}); err != nil {
			return nil, fmt.Errorf("read the agents that event %d names: %w", cut.event.ID, err)
		}
	}
	return s.ProjectVisibleSessions(ctx, s.Database(), slices.Collect(maps.Keys(named)), viewer)
}

func (cut eventCut) apply(sees, seesSession func(string) bool, seesEveryProject func() bool, results map[string]string) error {
	kind := cut.event.Type
	shown, err := contracts.ProjectableDispatchEvent(kind).Apply(cut.stored, cut.payload, sees, seesEveryProject, seesEveryProject, seesEveryProject)
	if err != nil {
		return err
	}
	resultsHidden, err := cut.hideResults(sees, results)
	if err != nil {
		return err
	}
	sessionsHidden, err := frameprojects.HideSessions(kind, cut.payload, sees, seesSession)
	if err != nil {
		return err
	}
	if resultsHidden || sessionsHidden {
		if shown, err = contracts.EncodeInStoredOrder(cut.stored, cut.payload); err != nil {
			return err
		}
	}
	if shown == nil {
		shown = cut.stored
	}
	if contracts.DispatchArtifactAttributionEvent(kind) {
		if shown, _, err = contracts.RedactDispatchActors(shown, cut.event.Project, sees, func(string) bool { return true }); err != nil {
			return err
		}
	}
	cut.event.Payload = json.RawMessage(shown)
	return nil
}

func (cut eventCut) hideResults(sees func(project string) bool, results map[string]string) (bool, error) {
	kind := cut.event.Type
	if kind == model.CheckStateChangedEventType {
		return contracts.KeepDispatchCheckResults(cut.payload, func(_ int, id string) (string, bool) {
			if strings.HasPrefix(id, CiResultIDPrefix) {
				return ciResultRole, true
			}
			role, readable := results[id]
			return role, readable
		})
	}
	hidden := false
	switch {
	case kind == resultSuperseded:
		_, later := results[cut.text("result_id")]
		_, earlier := results[cut.text("supersedes")]
		hidden = !later || !earlier
	case contracts.IsDispatchResultEvent(kind):
		project, named := contracts.IssueProject(cut.text(contracts.DispatchSecondIssueField(kind)))
		hidden = named && !sees(project)
	}
	return hidden && contracts.HideDispatchResult(cut.payload), nil
}

func (s *Server) readableResultRoles(ctx context.Context, viewer model.Viewer, cuts []eventCut) (map[string]string, error) {
	var ids []string
	for _, cut := range cuts {
		var named []string
		switch cut.event.Type {
		case model.CheckStateChangedEventType:
			if raw := cut.payload["results"]; raw != nil {
				if err := json.Unmarshal(raw, &named); err != nil {
					return nil, fmt.Errorf("decode the results that event %d names: %w", cut.event.ID, err)
				}
			}
		case resultSuperseded:
			named = []string{cut.text("result_id"), cut.text("supersedes")}
		}
		for _, id := range named {
			if apiform.CanonicalUUID(id) {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `select r.id::text, r.role from check_results r where r.id = any($1::uuid[]) and `+access.ResultClause("r", "$2"),
		ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read the results that the events name: %w", err)
	}
	roles := make(map[string]string, len(ids))
	var id, role string
	if _, err := pgx.ForEachRow(rows, []any{&id, &role}, func() error {
		roles[id] = role
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the results that the events name: %w", err)
	}
	return roles, nil
}
