package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Every read that hands a stored event to a reader cuts the parent and the ancestors the event
// names for that reader (model.Event.CutAncestryFor), and never the stored row: the v1 and v2
// issue, document and global event listings (cutEvents, for the request's own viewer, resolved
// once per request: eventReader), the /ws/live events subscription's live frames, its replay and
// its catch-up after an overflow (liveFrameFor, replayThrough, for the viewer the subscription
// resolves when it starts, at each catch-up and after each event that can move what it sees:
// sightMovingEvents), and a comment mention's delivery frame (mentionFrameEvent), whose recipient
// is a session Dispatch holds no credential of, so it is cut as for a reader that resolved to no
// viewer: parent null, and ancestors [] where the stored chain is known. A reader that resolves to
// no viewer is cut so everywhere. What each cut reads is the project of every key the events of
// one read name, in one statement for the read (readIssueProjects): the relay reads them once for
// each page it publishes and hands them to every subscriber with the page's events (relayedEvent).
//
// The outbox's envelope is not cut here: INFRA-3862's rule delivers or drops each message whole for
// each token. Nor are the other members of a payload that can name an issue (priority_from, a
// child event's child_key).

// sightMovingEvents are the events after which an events subscription resolves its reader's viewer
// again, before it cuts the events that follow: access/store.go appends project.access_changed on
// every write of a project's owner, visibility, access list or Slack channels and on a group's
// delete, and access_group.changed on every write of a group, and a project created can be one
// its reader sees.
var sightMovingEvents = map[string]bool{
	"project.access_changed": true,
	"access_group.changed":   true,
	"project.created":        true,
}

// readerViewer is what caller may read, as access.Resolve answers it for caller's credential, read
// as the deployment stands now whatever cut the request reads at: what an event names is cut by
// what its reader may read today. A caller that carries no credential resolves to no viewer (nil),
// and reads no issue an event names.
func (s *server) readerViewer(ctx context.Context, caller model.Actor) (*model.Viewer, error) {
	viewer, err := access.Resolve(asof.WithoutCut(ctx), s.deps.Store.Pool, caller)
	if errors.Is(err, access.ErrUnresolvedActor) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &viewer, nil
}

// eventReader is the request's caller as a read of the log binds it (model.Actor.Recorded, as
// actingReader answers it) and the viewer its events are cut for (readerViewer), each resolved once
// for the request. ok is false once it has answered the request with a refusal or an error.
func (s *server) eventReader(w http.ResponseWriter, r *http.Request) (who model.Actor, viewer *model.Viewer, ok bool) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, nil, false
	}
	if viewer, err = s.readerViewer(r.Context(), caller); err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, nil, false
	}
	return caller.Recorded(), viewer, true
}

// readIssueProjects is the project of each of keys, read by key from issues in one statement, as
// the deployment stands now; a key no row holds is absent. No key reads nothing.
func readIssueProjects(ctx context.Context, q queryer, keys []string) (model.IssueProjects, error) {
	projects := make(model.IssueProjects, len(keys))
	if len(keys) == 0 {
		return projects, nil
	}
	rows, err := q.Query(asof.WithoutCut(ctx), `select key, project_key from issues where key = any($1::text[])`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the issues the events name: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, project string
		if err := rows.Scan(&key, &project); err != nil {
			return nil, fmt.Errorf("read the projects of the issues the events name: %w", err)
		}
		projects[key] = project
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the projects of the issues the events name: %w", err)
	}
	return projects, nil
}

// namedIssueProjects is the project of every issue key events name (model.IssueKeysNamedBy), in
// one statement for them all, and none where they name no key.
func (s *server) namedIssueProjects(ctx context.Context, events []model.Event) (model.IssueProjects, error) {
	keys, err := model.IssueKeysNamedBy(events)
	if err != nil {
		return nil, err
	}
	return readIssueProjects(ctx, s.deps.Store.Pool, keys)
}

// cutEvents puts in place of each of events the copy a reader of viewer is given
// (model.Event.CutAncestryFor), from one read of the projects they name; an event the cut leaves as
// it is stays. A reader of no viewer reads no named key, so its cut reads nothing.
func (s *server) cutEvents(ctx context.Context, viewer *model.Viewer, events []model.Event) error {
	var projects model.IssueProjects
	if viewer != nil {
		var err error
		if projects, err = s.namedIssueProjects(ctx, events); err != nil {
			return err
		}
	}
	for index := range events {
		cut, changed, err := events[index].CutAncestryFor(viewer, projects)
		if err != nil {
			return err
		}
		if changed {
			events[index] = cut
		}
	}
	return nil
}

// writeSight writes into an event feed's validator what its reader sees, one line each, since the
// cut of every page decides by it which keys the page names: so no ETag or kept answer one reader
// was given answers another reader's request, and a change of what one reader sees changes its
// validator too.
func writeSight(hash io.Writer, viewer *model.Viewer) {
	switch {
	case viewer == nil:
		_, _ = fmt.Fprint(hash, "sight=none\n")
	case viewer.All:
		_, _ = fmt.Fprint(hash, "sight=all\n")
	default:
		_, _ = fmt.Fprintf(hash, "sight=%d\n", len(viewer.Sees))
		for _, project := range viewer.Sees {
			_, _ = fmt.Fprintf(hash, "sees=%s\n", project)
		}
	}
}

// liveFrameFor is event's frame on sub for a reader of viewer: the relay's one encoding, shared by
// every subscriber, where the cut leaves the event as it is, and a fresh encoding of the cut copy
// where it changes it (model.Event.CutAncestryFor over the projects the relay read for the page).
func liveFrameFor(sub string, event relayedEvent, viewer *model.Viewer) (LiveEventFrame, error) {
	cut, changed, err := event.Event.CutAncestryFor(viewer, event.Issues)
	if err != nil {
		return LiveEventFrame{}, err
	}
	if !changed {
		return liveEventFrame(sub, event), nil
	}
	encoded, err := encodeLiveEvent(cut)
	if err != nil {
		return LiveEventFrame{}, err
	}
	return liveEventFrame(sub, relayedEvent{Event: cut, Encoded: encoded, Issues: event.Issues}), nil
}
