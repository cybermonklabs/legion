package access

import (
	"context"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func socketViewer(ctx context.Context) model.Viewer {
	reader, _ := model.SocketReader(ctx)
	if reader.Viewer == nil {
		return model.Viewer{}
	}
	return *reader.Viewer
}

func (d *socketEventDelivery) follow(ctx context.Context, after int64, privateNow *string) bool {
	before := d.viewer
	d.viewer = socketViewer(d.ctx)
	if access.SeesEveryRow(d.viewer) {
		return true
	}
	lost := before.Open && !d.viewer.Open ||
		slices.ContainsFunc(before.Sees, func(project string) bool { return !d.viewer.Reads(project) }) ||
		privateNow != nil && access.HiddenByVisibility(d.viewer, *privateNow)
	if !lost {
		return true
	}
	endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "the reader no longer sees a project that it saw"})
	return false
}

func (d *socketEventDelivery) followAccessEvent(ctx context.Context, event model.Event, after int64) (again, ok bool) {
	var privateNow *string
	var staysPublic bool
	var err error
	switch event.Type {
	case model.ProjectAccessChangedEventType:
		var change model.ProjectAccessEventPayload
		change, err = storedPayload(model.ProjectAccessChanged, event)
		staysPublic = change.Visibility == model.ProjectPublic
		if change.Visibility == model.ProjectPrivate && change.Change == model.AccessVisibilityChanged && !slices.Contains(d.toldHidings, event.ID) {
			privateNow = &change.Project
		}
	case model.ProjectCreatedEventType:
		var created model.ProjectCreatedPayload
		created, err = storedPayload(model.ProjectCreated, event)
		staysPublic = created.Visibility == model.ProjectPublic
	case model.AccessGroupChangedEventType:
		staysPublic = true
	default:
		return false, true
	}
	if err != nil {
		d.server.Log().Warn("dispatch: decode event payload", "event_id", event.ID, "event_type", event.Type, "error", err)
	}
	if staysPublic && access.SeesEveryRow(d.viewer) {
		return false, true
	}
	current, _, err := (&Server{Server: d.server}).renewedSocketView(ctx, d.stream)
	if err != nil {
		endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not resolve the socket's viewer", err: err})
		return true, false
	}
	d.ctx = current
	return true, d.follow(ctx, after, privateNow)
}
