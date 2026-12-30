package api

import (
	"context"
	"errors"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var errReaderLostProject = errors.New("the reader no longer sees a project that it saw")

const madePrivateSQL = `(e.type = 'project.access_changed' and e.payload->>'change' = 'visibility'
	and e.payload->>'visibility' = 'private' and e.payload->>'project' <> all($2::text[]))`

// A group's change does not record whom it took out, so one of a group that does not hold the reader now counts as a loss.
const projectLostSQL = `(` + madePrivateSQL + ` and $3
	or e.type = 'project.access_changed' and e.payload->>'project' <> all($2::text[]) and (
		e.payload->>'change' in ('owner', 'person_removed') and c.principal = $4
		or e.payload->>'change' = 'group_removed' and exists (
			select 1 from access_group_members m where m.group_name = c.principal and m.person = $4))
	or e.type = 'access_group.changed' and e.payload->>'change' in ('updated', 'deleted') and not exists (
		select 1 from access_group_members m where m.group_name = e.payload->>'name' and m.person = $4))`

func (s *server) projectMadePrivateSince(ctx context.Context, viewer model.Viewer, since int64) (lost bool, err error) {
	err = s.deps.Store.Pool.QueryRow(systemLogRead(ctx), `
		select exists (select 1 from events e where e.id > $1 and `+madePrivateSQL+`)
	`, since, projectsSeen(viewer)).Scan(&lost)
	return lost, err
}

func (s *server) projectLostSince(ctx context.Context, viewer model.Viewer, since int64) (lost bool, err error) {
	err = s.deps.Store.Pool.QueryRow(systemLogRead(ctx), `
		select exists (
			select 1 from events e left join project_access_changes c on c.event_id = e.id
			where e.id > $1 and `+projectLostSQL+`)
	`, since, projectsSeen(viewer), viewer.Open, viewer.Person).Scan(&lost)
	return lost, err
}

func projectsSeen(viewer model.Viewer) []string {
	if viewer.Sees == nil {
		return []string{}
	}
	return viewer.Sees
}

// lostProjectBeforeResume says that a limited member may have lost a project since any id: no event records when a
// person's limit began, so the log cannot tell whether the page saw more before it.
func (s *server) lostProjectBeforeResume(ctx context.Context, stream liveStreamer, viewer model.Viewer, since int64) (bool, error) {
	if live, ok := stream.(*liveSubscriptionStream); ok && live.socket.lostProjectAfter(since) || viewer.Restricted {
		return true, nil
	}
	if viewerSeesEveryRow(viewer) {
		return false, nil
	}
	return s.projectLostSince(ctx, viewer, since)
}

// markProjectLost keeps where a subscription stood when its reader lost a project, so that this socket's next start says
// so whatever way the project was lost.
func (socket *liveSocket) markProjectLost(after int64) {
	socket.readMu.Lock()
	defer socket.readMu.Unlock()
	socket.projectLostBefore = max(socket.projectLostBefore, after+1)
}

func (socket *liveSocket) lostProjectAfter(since int64) bool {
	socket.readMu.Lock()
	defer socket.readMu.Unlock()
	return since < socket.projectLostBefore
}

// follow takes viewer for the reader's sight from here on. Every read of a page's rows comes after it, so no event later
// than the change that took a project is sent, and the page resumes from before that change.
func (d *socketEventDelivery) follow(ctx context.Context, viewer model.Viewer, after int64) error {
	before := d.viewer
	d.viewer = viewer
	if viewerSeesEveryRow(viewer) {
		return nil
	}
	lost := slices.ContainsFunc(before.Sees, func(project string) bool {
		_, sees := slices.BinarySearch(viewer.Sees, project)
		return !sees
	})
	if !lost && viewerSeesEveryRow(before) {
		// While nothing is restricted no refresh makes good a lost notice, so before can lack a project made since.
		var err error
		if lost, err = d.server.projectMadePrivateSince(ctx, viewer, after); err != nil {
			return err
		}
	}
	if lost {
		return errReaderLostProject
	}
	return nil
}

func (d *socketEventDelivery) followContext(ctx context.Context, after int64) bool {
	viewer, held := socketContextViewer(d.ctx)
	if !held {
		return true
	}
	if err := d.follow(ctx, viewer, after); err != nil {
		d.endBehind(ctx, after, eventsEnd{reason: "could not read whether the reader lost a project", err: err})
		return false
	}
	return true
}

func (d *socketEventDelivery) endBehind(ctx context.Context, after int64, end eventsEnd) {
	if errors.Is(end.err, errReaderLostProject) {
		if live, ok := d.stream.(*liveSubscriptionStream); ok {
			live.socket.markProjectLost(after)
		}
		end = eventsEnd{reason: errReaderLostProject.Error()}
	}
	endEventsBehind(ctx, d.stream, d.sub, after, end)
}
