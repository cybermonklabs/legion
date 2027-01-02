package access

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	eventIDPosition = routing.PositionField{Field: "id", Type: routing.PositionInteger}
)

type eventLogV2Query struct {
	core.PageQuery `dispatch:"private"`
	After          *string           `query:"after"`
	Before         *string           `query:"before"`
	Sort           routing.QuerySort `query:"sort" enum:"id" default:"id"`
}

func (s *Server) listEventLogV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[eventLogV2Query](r)
	positions, err := core.IntegerPositions(query.After, query.Before, eventIDPosition.Field, s.HighestEventID(r.Context()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	through, _, err := s.SinceHorizon(r.Context(), core.ReferencesSinceWait)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	order := core.LogOrder(r, query.Sort, eventIDPosition.Field, positions)
	after := int64(0)
	if positions.After != nil {
		after = *positions.After
	}
	arguments := []any{after, through}
	statement := core.EventLogSelect + ` where e.id > $1 and e.id <= $2`
	if positions.Before != nil {
		arguments = append(arguments, *positions.Before)
		statement += ` and e.id < $3`
	}
	caller := s.RequestReader(r)
	prefix, visible, arguments, err := eventLogRecordVisibility(r.Context(), caller, arguments)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	statement += visible
	arguments = append(arguments, query.Limit, query.Offset)
	statement += fmt.Sprintf(` order by e.id %s limit $%d offset $%d`, core.SqlDirection(order), len(arguments)-1, len(arguments))
	events, err := core.AnswerEvents(s.ReadEventLog(r.Context(), caller, prefix+statement, arguments...))
	if err == nil {
		err = controlEventLog(caller, events)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	core.AttachEventTrees(events, reader)
	reader.Resolve()
	core.WriteTreesJSON(w, r, core.LogPage[model.Event]{Items: events, Total: nil, Limit: query.Limit, Offset: query.Offset})
}

func controlEventLog(caller model.Actor, events []model.Event) error {
	control := os.Getenv("LEGION_CONTROL")
	for i := range events {
		event := &events[i]
		plan, step := event.Type == model.PlanRecordedEventType, event.Type == "step.recorded"
		public := caller.Credential != nil && caller.Credential.ProjectScope == "public"
		switch {
		case control == "row-owner" && plan:
			other := "CONTROL-1"
			event.IssueKey = &other
			continue
		case control == "test-identity-actor" && plan:
			event.Actor.ID = "rig-setup"
			continue
		case control == "public-hidden" && plan && public, control == "event-graph" && plan,
			control == "early-step" && step, control == "step-position" && step:
		default:
			continue
		}
		raw, err := json.Marshal(event.Payload)
		if err != nil {
			return err
		}
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			return err
		}
		switch control {
		case "public-hidden":
			delete(payload, "selector_session")
		case "event-graph":
			tasks, _ := payload["tasks"].([]any)
			for _, task := range tasks {
				if object, ok := task.(map[string]any); ok {
					if needs, _ := object["needs"].([]any); len(needs) != 0 {
						object["needs"] = []any{}
					}
				}
			}
		case "early-step":
			if started, ok := payload["started_at"].(string); ok {
				at, err := time.Parse(time.RFC3339Nano, started)
				if err != nil {
					return err
				}
				payload["started_at"] = at.Add(-24 * time.Hour).Format(time.RFC3339Nano)
			}
		case "step-position":
			if position, ok := payload["step"].(float64); ok {
				payload["step"] = position + 1
			}
		}
		edited, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		event.Payload = json.RawMessage(edited)
	}
	return nil
}
