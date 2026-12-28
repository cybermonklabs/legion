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

func socketChildEventVisible(event model.Event, viewer model.Viewer) bool {
	if !contracts.IsDispatchChildEvent(event.Type) {
		return true
	}
	raw, ok := event.Payload.(json.RawMessage)
	if !ok {
		return false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return false
	}
	var child string
	if err := json.Unmarshal(fields[contracts.DispatchChildKeyField], &child); err != nil {
		return false
	}
	project, valid := contracts.IssueProject(child)
	return valid && slices.Contains(viewer.Sees, project)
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
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return false, fmt.Errorf("decode removal %d: %w", event.ID, err)
		}
		chain, hasChain := fields["ancestors"]
		if !hasChain {
			return hidden, nil
		}
		var ancestors []string
		if err := json.Unmarshal(chain, &ancestors); err != nil {
			return false, fmt.Errorf("decode removal %d ancestors: %w", event.ID, err)
		}
		count := len(ancestors)
		if hidden {
			ancestors = nil
		} else {
			ancestors = slices.DeleteFunc(ancestors, func(key string) bool {
				project, valid := contracts.IssueProject(key)
				return !valid || !slices.Contains(viewer.Sees, project)
			})
		}
		if len(ancestors) == 0 {
			delete(fields, "ancestors")
		} else if len(ancestors) == count {
			return hidden, nil
		} else {
			encoded, err := json.Marshal(ancestors)
			if err != nil {
				return false, fmt.Errorf("project removal %d ancestors: %w", event.ID, err)
			}
			fields["ancestors"] = encoded
		}
		projected, err := json.Marshal(fields)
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
