package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/dispatchwire/report"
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
	actorHidden := hidesWorkflowEventActor(*event, viewer)
	if actorHidden {
		event.Actor = model.Actor{Kind: "system", ID: "dispatch"}
	}
	if contracts.IsDispatchChildEvent(event.Type) {
		return projectChildEventParent(event, viewer), nil
	}
	projection := contracts.ProjectableDispatchEvent(event.Type)
	if !projection.Needed() {
		return actorHidden, nil
	}
	payload, ok := event.Payload.(json.RawMessage)
	if !ok {
		return false, fmt.Errorf("event %d has no JSON payload to project", event.ID)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(payload), []byte("{")) {
		return actorHidden, nil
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
		return actorHidden, nil
	}
	event.Payload = projected
	return true, nil
}

func workflowEventActorScoped(kind string) bool {
	return kind == report.TaskChangedEvent || kind == report.Event || kind == "handoff.recorded"
}

func hidesWorkflowEventActor(event model.Event, viewer model.Viewer) bool {
	if !workflowEventActorScoped(event.Type) || event.Actor.Kind != "session" {
		return false
	}
	hidden := func(project string) bool {
		return project != "" && project != event.Project && !slices.Contains(viewer.Sees, project)
	}
	if event.Actor.Project != nil && hidden(*event.Actor.Project) {
		return true
	}
	if project, daemon := strings.CutPrefix(event.Actor.ID, legionDaemonSessionPrefix); daemon && hidden(project) {
		return true
	}
	if event.Actor.Act == nil {
		return false
	}
	project, daemon := strings.CutPrefix(event.Actor.Act.Session, legionDaemonSessionPrefix)
	return daemon && hidden(project)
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
