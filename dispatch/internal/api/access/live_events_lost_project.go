package access

import (
	"context"
	"slices"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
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

type accessChange struct {
	staysPublic bool
	privateNow  *string
}

func projectAccessChange(event model.Event) (accessChange, error) {
	stored, err := storedPayload(model.ProjectAccessChanged, event)
	change := accessChange{staysPublic: stored.Visibility == model.ProjectPublic}
	if stored.Visibility == model.ProjectPrivate && stored.Change == model.AccessVisibilityChanged {
		change.privateNow = &stored.Project
	}
	return change, err
}

func projectCreation(event model.Event) (accessChange, error) {
	created, err := storedPayload(model.ProjectCreated, event)
	return accessChange{staysPublic: created.Visibility == model.ProjectPublic}, err
}

func (d *socketEventDelivery) followAccessEvent(ctx context.Context, event model.Event, after int64) (again, ok bool) {
	read := judgedByPayload[event.Type].change
	if read == nil {
		return false, true
	}
	change, err := read(event)
	if err != nil {
		d.server.Log().Warn("dispatch: decode event payload", "event_id", event.ID, "event_type", event.Type, "error", err)
	}
	if change.staysPublic && access.SeesEveryRow(d.viewer) {
		return false, true
	}
	if slices.Contains(d.toldHidings, event.ID) {
		change.privateNow = nil
	}
	current, _, err := (&Server{Server: d.server}).renewedSocketView(ctx, d.stream)
	if err != nil {
		endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "could not resolve the socket's viewer", err: err})
		return true, false
	}
	d.ctx = current
	return true, d.follow(ctx, after, change.privateNow)
}
