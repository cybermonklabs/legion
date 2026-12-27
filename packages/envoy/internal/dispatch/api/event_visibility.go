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
)

func (s *server) eventSeesUnknownReplySource(ctx context.Context, viewer model.Viewer) func() bool {
	return sync.OnceValue(func() bool {
		var all bool
		err := s.deps.System.Pool.QueryRow(asof.WithoutCut(ctx), `select `+access.EveryProjectClause("$1"), access.VisibilityArgument(viewer)).Scan(&all)
		return err == nil && all
	})
}

func projectEventRelationships(event *model.Event, viewer model.Viewer, seesUnknownReplySource func() bool) (bool, error) {
	if contracts.IsDispatchChildEvent(event.Type) {
		return projectChildEventParent(event, viewer), nil
	}
	record := slices.Contains(model.RecordEventTypes, event.Type)
	projection := contracts.ProjectableDispatchEvent(event.Type)
	if !projection.Needed() && !record {
		return false, nil
	}
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return false, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
		return false, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		return false, fmt.Errorf("decode event %d: %w", event.ID, err)
	}
	sees := func(project string) bool { return slices.Contains(viewer.Sees, project) }
	if record {
		changed := false
		if event.Actor.Kind == "session" && contracts.IsLegionDaemonSession(event.Actor.ID) &&
			!sees(event.Actor.ID[len(contracts.LegionDaemonSessionPrefix):]) {
			event.Actor.ID = ""
			changed = true
		}
		var issue string
		if json.Unmarshal(fields["issue"], &issue) == nil {
			if project, valid := contracts.IssueProject(issue); valid && !sees(project) {
				delete(fields, "issue")
				projected, err := json.Marshal(fields)
				if err != nil {
					return false, fmt.Errorf("project event %d: %w", event.ID, err)
				}
				event.Payload = json.RawMessage(projected)
				changed = true
			}
		}
		return changed, nil
	}
	projected, err := projection.Apply(fields, sees, seesUnknownReplySource)
	if err != nil {
		return false, fmt.Errorf("project event %d: %w", event.ID, err)
	}
	if projected == nil {
		return false, nil
	}
	event.Payload = projected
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
