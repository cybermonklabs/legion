package api

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
	live, streams := d.stream.(*core.LiveSubscriptionStream)
	if !held || !streams {
		return false, true
	}
	var privateNow *string
	switch event.Type {
	case access.ProjectChanged:
		change, err := accessChangeOf(event)
		if err != nil {
			d.server.Log().Warn("dispatch: decode event payload", "event_id", event.ID, "event_type", event.Type, "error", err)
		}
		hidden := err == nil && change.Visibility == model.ProjectPrivate
		if hidden && change.Change == model.AccessVisibilityChanged {
			if !slices.Contains(d.toldHidings, event.ID) {
				privateNow = &change.Project
			}
		} else if err == nil && !hidden && access.SeesEveryRow(viewer) {
			return false, true
		}
	case access.GroupChanged:
		if access.SeesEveryRow(viewer) {
			return false, true
		}
	default:
		return false, true
	}
	live.Socket.ForgetReader()
	current, _, err := d.server.socketViewContext(ctx, d.stream)
	if err != nil {
		endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not resolve the socket's viewer", err: err})
		return true, false
	}
	d.ctx = current
	return true, d.follow(ctx, after, privateNow)
}

func accessChangeOf(event model.Event) (model.ProjectAccessEventPayload, error) {
	stored, _ := event.Payload.(json.RawMessage)
	payload, err := model.DecodeEventPayload(event.Type, stored)
	if err != nil {
		return model.ProjectAccessEventPayload{}, err
	}
	event.Payload = payload
	return model.ProjectAccessChanged.Payload(event)
}

func (d *socketEventDelivery) accessEventVisible(event model.Event) bool {
	viewer, held := socketViewer(d.ctx)
	if event.Type != access.ProjectChanged || !held || access.SeesEveryRow(viewer) {
		return true
	}
	change, err := accessChangeOf(event)
	return err == nil && viewer.Reads(change.Project)
}
