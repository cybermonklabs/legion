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
		err := s.deps.Store.Pool.QueryRow(asof.WithoutCut(ctx), `select `+access.EveryProjectClause("$1"), access.VisibilityArgument(viewer)).Scan(&all)
		return err == nil && all
	})
}

func projectEventRelationships(event *model.Event, viewer model.Viewer, seesUnknownReplySource func() bool) (bool, error) {
	if contracts.IsDispatchChildEvent(event.Type) {
		hidden := projectChildEventParent(event, viewer)
		if event.Type != contracts.DispatchChildRemoved {
			return hidden, nil
		}
		raw, ok := event.Payload.(json.RawMessage)
		if !ok {
			return false, fmt.Errorf("event %d has no JSON payload to project", event.ID)
		}
		var removal struct {
			Child     string   `json:"child_key"`
			Ancestors []string `json:"ancestors,omitzero"`
		}
		if err := json.Unmarshal(raw, &removal); err != nil {
			return false, fmt.Errorf("decode removal %d: %w", event.ID, err)
		}
		count := len(removal.Ancestors)
		if hidden {
			removal.Ancestors = nil
		} else {
			removal.Ancestors = slices.DeleteFunc(removal.Ancestors, func(key string) bool {
				project, valid := contracts.IssueProject(key)
				return !valid || !slices.Contains(viewer.Sees, project)
			})
		}
		if len(removal.Ancestors) == count {
			return hidden, nil
		}
		projected, err := json.Marshal(removal)
		if err != nil {
			return false, fmt.Errorf("project removal %d: %w", event.ID, err)
		}
		event.Payload = json.RawMessage(projected)
		return true, nil
	}
	projection := contracts.ProjectableDispatchEvent(event.Type)
	if !projection.Needed() {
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
	projected, err := projection.Apply(payload, fields, sees, seesUnknownReplySource)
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
