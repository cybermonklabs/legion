package api

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	projectAccessChanged = "project.access_changed"
	accessGroupChanged   = "access_group.changed"
)

// A group's change does not record whom it took out, so one of a group that does not hold the reader now counts as a loss.
const projectLostSQL = `(e.type = 'project.access_changed' and e.payload->>'project' <> all($2::text[]) and (
		$3 and e.payload->>'change' = 'visibility' and e.payload->>'visibility' = 'private'
		or e.payload->>'change' in ('owner', 'person_removed') and c.principal = nullif($4, '')
		or e.payload->>'change' = 'group_removed' and exists (
			select 1 from access_group_members m where m.group_name = c.principal and m.person = $4))
	or e.type = 'access_group.changed' and e.payload->>'change' in ('updated', 'deleted') and not exists (
		select 1 from access_group_members m where m.group_name = e.payload->>'name' and m.person = $4))`

func (s *server) projectLostSince(ctx context.Context, viewer model.Viewer, since int64) (lost bool, err error) {
	sees := viewer.Sees
	if sees == nil {
		sees = []string{}
	}
	err = s.Deps.Store.Pool.QueryRow(ctx, `
		select exists (
			select 1 from events e left join project_access_changes c on c.event_id = e.id
			where e.id > $1 and `+projectLostSQL+`)
	`, since, sees, viewer.Open, viewer.Person).Scan(&lost)
	return lost, err
}

// lostProjectBeforeResume says that a limited member may have lost a project since any id: no event records when a
// person's limit began, so the log cannot tell whether the page saw more before it.
func (s *server) lostProjectBeforeResume(ctx context.Context, stream core.LiveStreamer, readerCtx context.Context, since int64) (bool, error) {
	viewer, held := socketViewer(readerCtx)
	if !held {
		return false, nil
	}
	if live, ok := stream.(*core.LiveSubscriptionStream); ok && live.Socket.LostProjectAfter(since) || viewer.Restricted {
		return true, nil
	}
	if access.SeesEveryRow(viewer) {
		return false, nil
	}
	return s.projectLostSince(ctx, viewer, since)
}

func socketViewer(ctx context.Context) (model.Viewer, bool) {
	reader, held := model.SocketReader(ctx)
	if !held || reader.Viewer == nil {
		return model.Viewer{}, false
	}
	return *reader.Viewer, true
}

// follow ends the subscription where the reader no longer reads a project that it read before. privateNow is a project
// that the next event made private: the server may not have heard of its creation, so the reader before need not name it.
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
	lost := slices.ContainsFunc(before.Sees, func(project string) bool { return !viewer.Reads(project) }) ||
		privateNow != nil && viewer.Open && !viewer.Reads(*privateNow)
	if !lost {
		return true
	}
	if live, ok := d.stream.(*core.LiveSubscriptionStream); ok {
		live.Socket.LoseProjectAfter(after)
	}
	endEventsBehind(ctx, d.stream, d.sub, after, eventsEnd{reason: "the reader no longer sees a project that it saw"})
	return false
}

// followAccessEvent reads the reader again before an event that can have taken a project from it, since the notice of
// that change can come later than the event or never. d.epoch stays, so refresh still sends what the writer dropped.
func (d *socketEventDelivery) followAccessEvent(ctx context.Context, event model.Event, after int64) (again, ok bool) {
	viewer, held := socketViewer(d.ctx)
	live, streams := d.stream.(*core.LiveSubscriptionStream)
	if !held || !streams {
		return false, true
	}
	var privateNow *string
	switch event.Type {
	case projectAccessChanged:
		if change := accessChangeOf(event); change.Change == model.AccessVisibilityChanged && change.Visibility == model.ProjectPrivate {
			if !d.readsAgain {
				privateNow = &change.Project
			}
		} else if access.SeesEveryRow(viewer) {
			return false, true
		}
	case accessGroupChanged:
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

// accessChangeOf is the zero change where the payload cannot be read, so its event is of no project that anyone reads.
func accessChangeOf(event model.Event) (change model.ProjectAccessEventPayload) {
	stored, ok := event.Payload.(json.RawMessage)
	if !ok || json.Unmarshal(stored, &change) != nil {
		return model.ProjectAccessEventPayload{}
	}
	return change
}

func (d *socketEventDelivery) accessEventVisible(event model.Event) bool {
	viewer, held := socketViewer(d.ctx)
	return event.Type != projectAccessChanged || !held || access.SeesEveryRow(viewer) || viewer.Reads(accessChangeOf(event).Project)
}
