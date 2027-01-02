package conversations

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const (
	sessionAnswersWindow   = sessionanswers.Window
	sessionAnswersOldest   = 7 * 24 * time.Hour
	sessionAnswersMaxChars = 100_000
)

const sessionAnswersReadAccess = "Items from a project are included only if the caller may read that project. " +
	"An agent gets what a limited member wrote only if its credential names the project in which that stands or, where it stands in no project, one that its writer sees; this holds also while no project is private. " +
	"The same holds for an answer, a decline or a comment on another session's question that a limited member asked. " +
	"A session that its recorded projects, the projects it reached or the projects of a credential it used place in a private project the caller may not read " +
	"answers as a session Dispatch holds nothing for, to every caller but that session. " +
	"A limited member gets the same of every session that is not their own agent. " +
	"While a project is private, so does a session of which Dispatch has no record, to every caller but that session and a personal token. " +
	"Every other session answers every caller, also where an agent reads its own with a personal token: an answer, a decline or a comment on a conversation's file " +
	"is left out only where that conversation's session itself answers the caller as one Dispatch holds nothing for, " +
	"and, while a project is private or the caller is a limited member, a message with no issue is left out where the caller may not read it. " +
	"The answers carry the session's direct messages, so a credential without the person scope that names a person, a personal token, is refused " +
	"a session that now acts for another person (403 ACTOR_SESSION_MISMATCH), unless that session answers the caller " +
	"as one Dispatch holds nothing for, and every Legion daemon's session, known or not; the deployment's shared token and a " +
	"service-account token name no person and are not judged so."

const targetedCommentsText = "targeted_comments=true gives each item that the session's own attempt reached, sent or queued to the session or, with " +
	"command_outcomes, a failed accepted command, or that its own write's delivery to the session lists until that delivery's receipt, " +
	"as a comment marked targeted. Without it, a post that reached the session in a message frame, as Dispatch sent posts before it " +
	"stored messages as comments, comes as a message marked targeted, and every other post as a comment with no mark, one whose " +
	"delivery has no receipt yet among them: once its receipt tells of a message frame, an after read names it changed as a message " +
	"and removed as a comment. A value other than one true or false is 400 INVALID_QUERY."

// sessionAnswersAtACut is what both versions say of a read at a past time; start is the version's name
// for the start of the window.
func sessionAnswersAtACut(start string) string {
	return "At a cut the window counts from the cut: " + start + " defaults to 72 hours before the cut, a " + start +
		" more than 7 days before the cut is 400 INVALID_QUERY, and a " + start + " after the cut answers no items. Each item has its words at the cut. " +
		"A recipient that a write recorded at its commit counts where its event was written by the cut; any other recipient counts only where its event's published_at is at or before the cut, whenever it was recorded. " +
		"A delivery that a post's own write committed counts where it was committed by the cut and had by the cut no receipt, or none but those of attempts that a Retry of the message in another mode replaced, whatever it ended in; a delivery the listener took counts where its receipt is at or before the cut, and a delivery that any other Retry or an older build opened counts only so; with command_outcomes=true, an accepted command whose attempt had failed by the cut with a recorded outcome or a recognized stopped receipt counts too."
}

const sessionAnswersCursorRecovery = "the cursor is stale or too far behind: read the whole list again, with no after, for a new cursor"

// refuseAnswersOfAnotherPerson holds a read of a session's answers to the person rule of a direct
// conversation's read (RefuseNamedConversationSession): the answers carry the direct messages
// written to the session, which a credential without the person scope reads only as a session of
// its own person. A refusal says that the session exists and works for somebody else, so where the
// session is out of the caller's sight it answers hidden in its place, and the read lists nothing.
// The refusal of a Legion daemon's session says neither, since every daemon's name gets it
// (core.NamesDaemonSession): it comes before the sight, and no such session is hidden in its place.
// A session that reads its own answers is neither refused nor hidden.
//
// The owner is read before the sight, because a broker's request commits the place of its session
// before the session's owner: a session whose owner stands is judged with its place. An owner that
// cannot be read fails the request before the sight is asked, so a hidden session and one that
// Dispatch does not know fail alike.
//
// A personal token is told of a hidden session whether or not it is refused, since a read that lists
// nothing for that reason is no use of the session (recordAnswersRead). It keeps the list of a session
// without a record. Every other caller finds such a session as it finds a hidden one
// (sessionanswers.Unfound).
func (s *Server) refuseAnswersOfAnotherPerson(ctx context.Context, caller model.Actor, session string) (hidden bool, err error) {
	if core.CredentialProvesSession(caller) && caller.ID == session {
		return false, nil
	}
	holdsPerson, personal := caller.Credential.Holds(model.ScopePerson), core.HoldsPersonalToken(caller)
	if !holdsPerson && core.NamesDaemonSession(session) {
		if err := s.RefuseNamedConversationSession(ctx, s.StoreOf(ctx).Pool, caller, session); err != nil {
			return false, err
		}
	}
	viewer, err := s.ViewerAt(ctx, caller)
	if err != nil {
		return false, err
	}
	var refusal error
	if !holdsPerson || personal && !access.SeesEveryRow(viewer) {
		refusal = s.RefuseNamedConversationSession(ctx, s.StoreOf(ctx).Pool, caller, session)
		if refusal != nil && !core.RefusesAnotherPerson(refusal) {
			return false, refusal
		}
	}
	if holdsPerson {
		refusal = nil
	}
	judge := sessionanswers.OutOfSight
	if refusal == nil && !personal {
		judge = sessionanswers.Unfound
	}
	if hidden, err = judge(ctx, s.StoreOf(ctx).Pool, viewer, session); err != nil || hidden {
		return hidden, err
	}
	return false, refusal
}

// answersCursorViewer reads caller's projects afresh for an answers read that takes or answers a
// cursor, and answers r carrying them. It is called after the read's horizon: the request's own read
// of them came first, at its admission, and a project that the caller gained between the two would be
// neither in the list at the horizon nor in an event that a later after read walks.
func (s *Server) answersCursorViewer(r *http.Request, caller model.Actor) (*http.Request, model.Viewer, error) {
	ctx, viewer, err := core.SnapshotViewerOf(core.WithRequestViewer(r.Context(), caller), s.StoreOf(r.Context()).Pool)
	if err != nil {
		return r, model.Viewer{}, err
	}
	return r.WithContext(ctx), viewer, nil
}

// cursorMayPass says whether an answers read as viewer, whose projects were read after horizon, may
// answer a cursor at horizon. It may not where the read leaves out what a later after read takes for
// seen there. A project made private after horizon was public at horizon, which is all a later read
// asks (access.GainedBetween), though this one hides what the project holds. And hidden, which
// empties the read, was judged at the request's admission: the caller can have gained the session's
// project since. It is judged again by the rule of that admission (refuseAnswersOfAnotherPerson), so a
// session without a record answers a cursor as a hidden one does.
func (s *Server) cursorMayPass(ctx context.Context, caller model.Actor, viewer model.Viewer, session string, hidden bool, horizon int64) (bool, error) {
	var losses access.Losses
	err := store.AsOwnerIn(ctx, s.StoreOf(ctx).Pool, store.OwnerReadsSessionAnswers, func(q store.Queryer) (err error) {
		losses, err = access.LossesSince(ctx, q, viewer, horizon)
		return err
	})
	if err != nil || viewer.Open && len(losses.Hidings) > 0 {
		return false, err
	}
	if !hidden {
		return true, nil
	}
	judge := sessionanswers.Unfound
	if core.HoldsPersonalToken(caller) {
		judge = sessionanswers.OutOfSight
	}
	return judge(ctx, s.StoreOf(ctx).Pool, viewer, session)
}

// recordAnswersRead records a read of session's answers as a use of it. Its callers have checked the
// query and have not read the list: a refused query is no use, and a list read before the record is
// judged without it, while its cursor passes over what it left out. So where the record fails, the
// read goes on only if the caller finds the session without it.
func (s *Server) recordAnswersRead(w http.ResponseWriter, r *http.Request, session string, hidden bool) bool {
	if hidden {
		return true
	}
	if err := s.ReadThroughSession(r, session, func(ctx context.Context) (bool, error) {
		return s.ReadsRow(ctx, routing.ProjectPathSession, core.StepPath{"session_id": session})
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *Server) ListSessionAnswers(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	session, err := core.RequestSessionID(r)
	hidden := false
	if err == nil {
		hidden, err = s.refuseAnswersOfAnotherPerson(r.Context(), caller, session)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := r.URL.Query()
	if _, after := query["after"]; after {
		s.listSessionAnswerChanges(w, r, caller, session, hidden, query)
		return
	}
	now, atCut := s.answersTime(r.Context())
	since, err := parseSessionAnswersSince(query, now, atCut)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	maxChars, limited, valid := apiform.QueryInt(query, "max_chars", 1, sessionAnswersMaxChars)
	if limited && !valid {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery,
			"max_chars must be one integer from 1 to %d", sessionAnswersMaxChars))
		return
	}
	commandOutcomes, declared, valid := apiform.QueryBool(query, "command_outcomes", false, false)
	if declared && !valid {
		core.WriteError(w, r, apicode.InvalidQuery, "command_outcomes must be true or false")
		return
	}
	targetedComments, declared, valid := apiform.QueryBool(query, "targeted_comments", false, false)
	if declared && !valid {
		core.WriteError(w, r, apicode.InvalidQuery, "targeted_comments must be true or false")
		return
	}
	if !s.recordAnswersRead(w, r, session, hidden) {
		return
	}
	needsCursor, listed := !atCut && !limited, !hidden && !since.After(now)
	var cursor string
	items := []model.SessionAnswer{}
	var horizon int64
	var proven bool
	if needsCursor {
		if horizon, proven, err = s.SinceHorizon(r.Context(), core.ReferencesSinceWait); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var viewer model.Viewer
	switch {
	case needsCursor:
		r, viewer, err = s.answersCursorViewer(r, caller)
	case listed:
		viewer, err = s.ViewerAt(r.Context(), caller)
	}
	if err == nil && proven {
		proven, err = s.cursorMayPass(r.Context(), caller, viewer, session, hidden, horizon)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	switch {
	case proven && !listed:
		position, err := sessionanswers.PositionAt(r.Context(), s.StoreOf(r.Context()).Pool, viewer, horizon, now.Add(-sessionAnswersOldest))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		cursor = position.Cursor()
	case proven:
		position, read, err := sessionanswers.ListAsOf(r.Context(), s.StoreOf(r.Context()).Pool, viewer, session, horizon, since, now.Add(-sessionAnswersOldest), commandOutcomes, targetedComments)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		cursor, items = position.Cursor(), read
	case listed:
		if items, err = sessionanswers.List(r.Context(), s.StoreOf(r.Context()).Pool, viewer, session, since, commandOutcomes, targetedComments); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	within := items
	if limited {
		within = sessionAnswersWithin(items, maxChars)
	}
	response := displaymodel.SessionAnswersResponse{
		SessionID: session, Since: since, Total: len(items), Items: displaymodel.SessionAnswersWithTrees(within), Cursor: cursor,
	}
	trees := texttrees.Wanted(r)
	if err := s.sessionAnswersAtTheCut(r.Context(), response.Items, trees); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), trees)
	shapeSessionAnswers(reader, response.Items)
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, response)
}

func shapeSessionAnswers(reader *texttrees.Reader, items []displaymodel.SessionAnswerWithTrees) {
	if reader == nil {
		return
	}
	for index := range items {
		item := &items[index]
		reader.TextIn(texttrees.ModeOfKind(item.Kind), &item.TextTree, item.Text)
		if item.Ask != nil {
			reader.Text(&item.Ask.QuestionTree, item.Ask.Question)
		}
		texttrees.RegisterSelectedLabels(reader, item.Selected, &item.SelectedTrees)
	}
}

func (s *Server) listSessionAnswerChanges(w http.ResponseWriter, r *http.Request, caller model.Actor, session string, hidden bool, query url.Values) {
	values := query["after"]
	if len(values) != 1 {
		core.WriteError(w, r, apicode.InvalidQuery, "after must be one cursor an answers read answered")
		return
	}
	for _, parameter := range []string{"since", "max_chars"} {
		if _, present := query[parameter]; present {
			core.WriteError(w, r, apicode.InvalidQuery,
				"after reads everything that changed since the read that answered its cursor, so it takes no since and no max_chars")
			return
		}
	}
	after, err := sessionanswers.ParseCursor(values[0])
	if errors.Is(err, sessionanswers.ErrCursorStale) {
		core.WriteError(w, r, apicode.AnswersCursorStale, sessionAnswersCursorRecovery)
		return
	}
	if err != nil {
		core.WriteError(w, r, apicode.InvalidQuery, "after must be the cursor an answers read answered")
		return
	}
	commandOutcomes, declared, valid := apiform.QueryBool(query, "command_outcomes", false, false)
	if declared && !valid {
		core.WriteError(w, r, apicode.InvalidQuery, "command_outcomes must be true or false")
		return
	}
	targetedComments, declared, valid := apiform.QueryBool(query, "targeted_comments", false, false)
	if declared && !valid {
		core.WriteError(w, r, apicode.InvalidQuery, "targeted_comments must be true or false")
		return
	}
	if !s.recordAnswersRead(w, r, session, hidden) {
		return
	}
	answer := displaymodel.SessionAnswersChanges{
		SessionID: session, Cursor: after.Cursor(), Changed: []displaymodel.SessionAnswerWithTrees{}, Removed: []model.SessionAnswerRef{},
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		routing.WriteJSON(w, http.StatusOK, answer)
		return
	}
	horizon, _, err := s.SinceHorizon(r.Context(), core.ReferencesSinceWait)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	since := s.Clock().Now().UTC().Add(-sessionAnswersOldest)
	// A process that proved no observation yet has the horizon 0.
	horizon = max(horizon, after.ID)
	r, viewer, err := s.answersCursorViewer(r, caller)
	passes := false
	if err == nil {
		passes, err = s.cursorMayPass(r.Context(), caller, viewer, session, hidden, horizon)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	change, err := sessionanswers.Changes(r.Context(), s.StoreOf(r.Context()).Pool, viewer, session, hidden, after, horizon, since, commandOutcomes, targetedComments)
	if errors.Is(err, sessionanswers.ErrCursorStale) {
		core.WriteError(w, r, apicode.AnswersCursorStale, sessionAnswersCursorRecovery)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if passes {
		answer.Cursor = change.Next.Cursor()
	}
	answer.Changed, answer.Removed = displaymodel.SessionAnswersWithTrees(change.Changed), change.Removed
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	shapeSessionAnswers(reader, answer.Changed)
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, answer)
}

func parseSessionAnswersSince(query url.Values, now time.Time, atCut bool) (time.Time, error) {
	values, present := query["since"]
	if !present {
		return now.Add(-sessionAnswersWindow), nil
	}
	if len(values) != 1 {
		return time.Time{}, core.Errorf(apicode.InvalidQuery, "since must be one RFC3339 timestamp")
	}
	since, err := time.Parse(time.RFC3339, values[0])
	if err != nil {
		return time.Time{}, core.Errorf(apicode.InvalidQuery, "since must be an RFC3339 timestamp")
	}
	return sessionAnswersStart("since", since, now, atCut)
}

// answersTime is the time that a read's window counts from: its cut, else the server's clock.
func (s *Server) answersTime(ctx context.Context) (now time.Time, atCut bool) {
	if cut, atCut := asof.CutFrom(ctx); atCut {
		return cut.Time(), true
	}
	return s.Clock().Now().UTC(), false
}

func sessionAnswersStart(name string, start, now time.Time, atCut bool) (time.Time, error) {
	start = start.UTC()
	oldest := now.Add(-sessionAnswersOldest)
	if atCut {
		if start.Before(oldest) {
			return time.Time{}, core.Errorf(apicode.InvalidQuery, "%s must be no more than 7 days before the cut", name)
		}
		return start, nil
	}
	if start.Before(oldest) {
		return time.Time{}, core.Errorf(apicode.InvalidQuery, "%s must be no more than 7 days ago", name)
	}
	if start.After(now) {
		return time.Time{}, core.Errorf(apicode.InvalidQuery, "%s must not be in the future", name)
	}
	return start, nil
}

func sessionAnswersWithin(items []model.SessionAnswer, maxChars int) []model.SessionAnswer {
	sum := 0
	for index, item := range items {
		sum += text.Units16(item.Text) + text.Units16(item.DispatchWords)
		if sum > maxChars {
			return items[:index+1]
		}
	}
	return items
}
