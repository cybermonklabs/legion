package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/activitytimeline"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// SessionActivityQuery is the query of GET /api/v2/sessions/{id}/activity.
type SessionActivityQuery struct {
	Project string     `query:"project" required:"true" description:"The project whose issues reach the session. The answer holds only the issues of this project that the session worked on."`
	From    *time.Time `query:"from" required:"true" description:"The start of the window, an RFC3339 time, included."`
	To      *time.Time `query:"to" required:"true" description:"The end of the window, an RFC3339 time, excluded. At most 7 days after from."`
	Cut     *time.Time `query:"cut" description:"The instant every figure is read through, an RFC3339 time not after the request: spans stored and events written after it are left out. The request's clock where the query names none."`
}

// IssueSessionsQuery is the query of GET /api/v2/issues/{key}/activity/sessions.
type IssueSessionsQuery struct {
	Project string     `query:"project" required:"true" description:"The project of the issue."`
	From    *time.Time `query:"from" required:"true" description:"The start of the window, an RFC3339 time, included."`
	To      *time.Time `query:"to" required:"true" description:"The end of the window, an RFC3339 time, excluded. At most 7 days after from."`
	Cut     *time.Time `query:"cut" description:"The instant every figure is read through, an RFC3339 time not after the request. The request's clock where the query names none."`
	Role    string     `query:"role" description:"Keep only the agents that worked in this role. Every agent where the query names none."`
}

func (s *server) getSessionActivityV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[SessionActivityQuery](r)
	session := r.PathValue("id")
	if session == "" {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "the path names a session id"))
		return
	}
	read, ok := s.activityDetailRead(w, r, query.Project, query.From, query.To, query.Cut)
	if !ok {
		return
	}
	detail, err := activitytimeline.Session(r.Context(), read, session)
	if err != nil {
		s.WriteHandlerError(w, r, activityDetailRefusal(err, ""))
		return
	}
	core.WriteJSON(w, http.StatusOK, detail)
}

func (s *server) getIssueSessionsActivityV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[IssueSessionsQuery](r)
	key := r.PathValue("key")
	read, ok := s.activityDetailRead(w, r, query.Project, query.From, query.To, query.Cut)
	if !ok {
		return
	}
	agents, err := activitytimeline.IssueAgents(r.Context(), read, key, query.Role)
	if err != nil {
		s.WriteHandlerError(w, r, activityDetailRefusal(err, key))
		return
	}
	core.WriteJSON(w, http.StatusOK, agents)
}

// activityDetailRead checks the window and the cut, resolves the caller's scope of the project and
// gives the readers their sources: the store's spans where the deployment reads the store, and
// Dispatch's record. It writes the refusal itself and answers false when the read cannot start.
func (s *server) activityDetailRead(w http.ResponseWriter, r *http.Request, project string, from, to, cut *time.Time) (activitytimeline.Read, bool) {
	window, err := activity.NewWindow(from, to)
	if err != nil {
		var refusal *activity.Refusal
		if errors.As(err, &refusal) {
			err = core.Errorf(apicode.InvalidQuery, "%s", refusal.Text)
		}
		s.WriteHandlerError(w, r, err)
		return activitytimeline.Read{}, false
	}
	now := time.Now().UTC()
	if cut != nil {
		if cut.After(now) {
			s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "cut must not be after the request's clock"))
			return activitytimeline.Read{}, false
		}
		now = cut.UTC()
	}
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		s.WriteHandlerError(w, r, core.ErrNoAdmittedCaller)
		return activitytimeline.Read{}, false
	}
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return activitytimeline.Read{}, false
	}
	ctx := r.Context()
	db := s.StoreOf(ctx).Pool
	scope, err := activity.Resolve(ctx, db, viewer, project, activity.Selector{})
	if err != nil {
		s.WriteHandlerError(w, r, activityDetailRefusal(err, ""))
		return activitytimeline.Read{}, false
	}
	read := activitytimeline.Read{
		Window: window,
		Scope:  scope,
		Recheck: func(ctx context.Context) (activity.Scope, error) {
			current, err := s.ViewerOf(ctx, caller)
			if err != nil {
				return activity.Scope{}, err
			}
			return activity.Resolve(ctx, db, current, project, activity.Selector{})
		},
		Now:    now,
		Record: activitytimeline.PGRecord{DB: db, Origins: s.Deps.Origins},
	}
	switch {
	case s.Deps.ActivitySpans != nil:
		read.Spans = s.Deps.ActivitySpans
	case s.Deps.Telemetry != nil:
		read.Spans = ActivitySpanReader{Reader: s.Deps.Telemetry}
	}
	return read, true
}

// activityDetailRefusal is the answer of a detail read that did not finish: a project the viewer
// does not read, or loses during the read, is 404 PROJECT_NOT_FOUND with nothing of the project; a
// session no issue of the scope reaches is 404 NOT_FOUND, in the same words for a session that does
// not exist and one of another project; an issue that is not in the scope is 404 ISSUE_NOT_FOUND.
func activityDetailRefusal(err error, key string) error {
	switch {
	case errors.Is(err, activity.ErrOutOfReach):
		return core.ErrProjectNotFound()
	case errors.Is(err, activitytimeline.ErrSessionNotFound):
		return core.Errorf(apicode.NotFound, "no session of this project and window has this id")
	case errors.Is(err, activitytimeline.ErrIssueNotFound):
		return core.IssueNotFoundV2(key)
	}
	return err
}

// ActivitySpanReader is the SpanSource over the store's activity views, read as Dispatch's read
// login.
type ActivitySpanReader struct{ Reader *telemetry.Reader }

// Spans reads the spans of sessions that start inside the window.
func (a ActivitySpanReader) Spans(ctx context.Context, sessions []string, window activity.Window) ([]activitytimeline.Span, error) {
	rows, err := a.Reader.ActivitySpans(ctx, sessions, window.From, window.To)
	if err != nil {
		return nil, err
	}
	spans := make([]activitytimeline.Span, len(rows))
	for i, row := range rows {
		spans[i] = activitytimeline.Span{SessionID: row.SessionID, AgentName: row.AgentName, SpanID: row.SpanID,
			ParentSpanID: row.ParentSpanID, Kind: row.Kind, Name: row.NameTail, StartTime: row.StartTime, EndTime: row.EndTime,
			CreatedAt: row.CreatedAt, IsError: row.IsError, ErrorType: row.ErrorType, WaitKind: row.WaitKind, Issue: row.Issue,
			Role: row.Role, Cost: row.Cost, TotalTokens: row.TotalTokens}
	}
	return spans, nil
}

// IssueSessions reads the sessions whose spans name one of issues inside the window.
func (a ActivitySpanReader) IssueSessions(ctx context.Context, issues []string, window activity.Window) ([]activitytimeline.IssueSpanSession, error) {
	rows, err := a.Reader.ActivityIssueSpans(ctx, issues, window.From, window.To)
	if err != nil {
		return nil, err
	}
	sessions := make([]activitytimeline.IssueSpanSession, len(rows))
	for i, row := range rows {
		sessions[i] = activitytimeline.IssueSpanSession{Issue: row.Issue, SessionID: row.SessionID, AgentName: row.AgentName,
			Role: row.Role, FirstAt: row.FirstAt, LastAt: row.LastAt, Spans: int(row.Spans)}
	}
	return sessions, nil
}
