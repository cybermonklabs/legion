package api

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const projectCreated = "project.created"

func socketViewer(ctx context.Context) (model.Viewer, bool) {
	reader, held := model.SocketReader(ctx)
	if !held || reader.Viewer == nil {
		return model.Viewer{}, false
	}
	return *reader.Viewer, true
}

func (d *socketEventDelivery) follow(ctx context.Context, after int64, privateNow *string) bool {
	viewer, held := socketViewer(d.ctx)
	if !held {
		return true
	}
	before := d.viewer
	d.viewer = viewer
	if access.SeesEveryRow(viewer) {
		return true
	}
	lost := before.Open && !viewer.Open ||
		slices.ContainsFunc(before.Sees, func(project string) bool { return !viewer.Reads(project) }) ||
		privateNow != nil && access.HiddenByVisibility(viewer, *privateNow)
	if !lost {
		return true
	}
	endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "the reader no longer sees a project that it saw"})
	return false
}

func (d *socketEventDelivery) followAccessEvent(ctx context.Context, event model.Event, after int64) (again, ok bool) {
	viewer, held := socketViewer(d.ctx)
	if !held {
		return false, true
	}
	var privateNow *string
	switch event.Type {
	case access.ProjectChanged:
		change := accessChangeOf(event)
		hidden := change.Visibility == model.ProjectPrivate
		if hidden && change.Change == model.AccessVisibilityChanged {
			if !slices.Contains(d.toldHidings, event.ID) {
				privateNow = &change.Project
			}
		} else if !hidden && access.SeesEveryRow(viewer) {
			return false, true
		}
	case access.GroupChanged, projectCreated:
		if access.SeesEveryRow(viewer) {
			return false, true
		}
	default:
		return false, true
	}
	current, _, err := d.server.renewedSocketView(ctx, d.stream)
	if err != nil {
		endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not resolve the socket's viewer", err: err})
		return true, false
	}
	d.ctx = current
	return true, d.follow(ctx, after, privateNow)
}

func accessChangeOf(event model.Event) (change model.ProjectAccessEventPayload) {
	stored, ok := event.Payload.(json.RawMessage)
	if !ok || json.Unmarshal(stored, &change) != nil {
		return model.ProjectAccessEventPayload{}
	}
	return change
}
