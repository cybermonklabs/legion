package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/activitytimeline"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SessionActivityQuery is the query of GET /api/v2/sessions/{host_ref}/{id}/activity.
type SessionActivityQuery struct {
	Project string     `query:"project" required:"true" description:"The project whose issues reach the session. The answer holds only the issues of this project that tie or visit it."`
	From    *time.Time `query:"from" required:"true" description:"The start of the window, an RFC3339 time, included."`
	To      *time.Time `query:"to" required:"true" description:"The end of the window, an RFC3339 time, excluded. At most 7 days after from."`
	Include []string   `query:"include,comma" enum:"tool_calls,intervals,compactions,transcript" description:"The parts of the session to read. A part the query does not name is null."`
	After   string     `query:"after" description:"Where the transcript page starts: the transcript_next of the page before it, written as the entry's RFC3339 time, a comma and its entry id."`
	Limit   int        `query:"limit" description:"How many transcript entries the page holds, 1 to 200; 50 where the query names none."`
}

func (s *server) getSessionActivityV2(w http.ResponseWriter, r *http.Request) {
	if _, err := s.ReadyPool(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	_, viewer, ok := s.ActingViewer(w, r)
	if !ok {
		return
	}
	query := core.V2Query[SessionActivityQuery](r)
	read, err := sessionActivityRead(query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read.HostRef, read.SessionID = r.PathValue("host_ref"), r.PathValue("id")
	if read.HostRef == "" || read.SessionID == "" {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "the path names a host reference and a session id"))
		return
	}
	ctx := r.Context()
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	read.Store = s.Deps.ActivityStore
	read.Now = time.Now().UTC()
	read.Recheck = func(ctx context.Context) (activity.Scope, error) {
		return activity.Resolve(ctx, s.StoreOf(ctx).Pool, viewer, query.Project, activity.Selector{})
	}
	if read.Scope, err = sessionActivityScope(ctx, tx, viewer, query.Project); err != nil {
		s.WriteHandlerError(w, r, sessionActivityRefusal(err))
		return
	}
	detail, err := activitytimeline.Session(s.Deps.ActivitySessions)(ctx, read)
	if err != nil {
		s.WriteHandlerError(w, r, sessionActivityRefusal(err))
		return
	}
	routing.WriteJSON(w, http.StatusOK, detail)
}

func sessionActivityScope(ctx context.Context, q store.Queryer, viewer model.Viewer, project string) (activity.Scope, error) {
	return activity.Resolve(ctx, q, viewer, project, activity.Selector{})
}

func sessionActivityRead(query SessionActivityQuery) (activitytimeline.SessionRead, error) {
	window, err := activity.NewWindow(query.From, query.To)
	if err != nil {
		var refusal *activity.Refusal
		if errors.As(err, &refusal) {
			return activitytimeline.SessionRead{}, core.Errorf(apicode.InvalidQuery, "%s", refusal.Text)
		}
		return activitytimeline.SessionRead{}, err
	}
	read := activitytimeline.SessionRead{Window: window, Include: query.Include, Limit: query.Limit}
	if query.Limit < 0 || query.Limit > activitytimeline.MaxTranscriptLimit {
		return activitytimeline.SessionRead{}, core.Errorf(apicode.InvalidLimit, "limit is 1 to %d", activitytimeline.MaxTranscriptLimit)
	}
	if read.After, err = transcriptCursorOf(query.After); err != nil {
		return activitytimeline.SessionRead{}, err
	}
	return read, nil
}

func transcriptCursorOf(after string) (activitytimeline.TranscriptCursor, error) {
	if after == "" {
		return activitytimeline.TranscriptCursor{}, nil
	}
	at, entry, found := strings.Cut(after, ",")
	when, err := time.Parse(time.RFC3339Nano, at)
	if !found || entry == "" || err != nil {
		return activitytimeline.TranscriptCursor{}, core.Errorf(apicode.InvalidQuery, "after is the transcript_next of the page before it: an RFC3339 time, a comma and an entry id")
	}
	return activitytimeline.TranscriptCursor{At: when.UTC(), EntryID: entry}, nil
}

// sessionActivityRefusal is the answer of a read that did not finish: a project the viewer does
// not read, or loses during the read, is 404 PROJECT_NOT_FOUND with nothing of the project; a
// session the viewer reaches through no issue of its scope is 404 NOT_FOUND, in the same words
// for a session that does not exist, one of another project and one the views do not give; a tie
// read that failed is 503.
func sessionActivityRefusal(err error) error {
	switch {
	case errors.Is(err, activity.ErrOutOfReach):
		return core.Errorf(apicode.ProjectNotFound, "no project has the key the request names, or the caller cannot read it")
	case errors.Is(err, activitytimeline.ErrSessionNotFound):
		return core.Errorf(apicode.NotFound, "no session of this project and window has this id")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	}
	return core.Errorf(apicode.ActivityStoreUnavailable, "the transcript store could not be read to prove which issues reach this session")
}
