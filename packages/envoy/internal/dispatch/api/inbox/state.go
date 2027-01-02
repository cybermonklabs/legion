package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type userState map[string]model.UserIssueState

func (s *Server) getUserState(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	seen, args := "", []any{actor.ID}
	if !access.SeesEveryRow(viewer) {
		seen, args = ` and `+access.ProjectClause(access.KeyProjectSQL("issue_key"), "$2"), append(args, access.VisibilityArgument(viewer))
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), `
		select issue_key, pinned, last_read_seq, dismissed, seq
		from user_issue_state where login = $1`+seen+` order by issue_key
	`, args...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	state := userState{}
	for rows.Next() {
		var key string
		var value model.UserIssueState
		var dismissed []byte
		if err := rows.Scan(&key, &value.Pinned, &value.LastReadSeq, &dismissed, &value.Seq); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := json.Unmarshal(dismissed, &value.Dismissed); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		state[key] = value
	}
	if err := rows.Err(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, state)
}

type userIssueStateInput struct {
	Pinned      *bool        `json:"pinned"`
	LastReadSeq *int         `json:"last_read_seq"`
	Dismissed   *[]string    `json:"dismissed"`
	Seq         *int64       `json:"seq"`
	Actor       *model.Actor `json:"actor"`
}

type userStateStaleError struct {
	Code  string               `json:"code"`
	Error string               `json:"error"`
	State model.UserIssueState `json:"state"`
}

func (s *Server) putUserState(w http.ResponseWriter, r *http.Request) {
	var input userIssueStateInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	if actor, ok = s.ActSessionFromBody(w, r, actor, input.Actor); !ok {
		return
	}
	if err := lastReadSeqRefusal(input.LastReadSeq); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.Dismissed != nil {
		apiform.WarnLoneCR(r.Context(), "dismissed", (*input.Dismissed)...)
	}
	value, err := s.writeUserIssueState(r.Context(), actor, r.PathValue("key"), input, func(tx pgx.Tx, value model.UserIssueState, event model.Event) error {
		return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: value, Events: []model.Event{event}})
	})
	var stale *userStateStale
	if errors.As(err, &stale) {
		core.WriteBody(w, r, apicode.StateStale, 0, func(name string) any {
			return userStateStaleError{Code: name, Error: stale.Error(), State: stale.state}
		})
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, value)
}

func lastReadSeqRefusal(seq *int) error {
	if seq != nil && (*seq < 0 || !core.FitsIntegerColumn(*seq)) {
		return core.Errorf(apicode.InvalidState, "last_read_seq must be from 0 to %d", core.MaxIntegerColumn)
	}
	return nil
}

type userStateStale struct {
	state model.UserIssueState
}

func (stale *userStateStale) Error() string { return "user state was updated by another write" }

func (s *Server) writeUserIssueState(
	ctx context.Context, actor model.Actor, key string, input userIssueStateInput,
	last func(pgx.Tx, model.UserIssueState, model.Event) error,
) (model.UserIssueState, error) {
	tx, err := s.beginMarkInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		project, err := markedIssueProject(ctx, tx, key)
		if err != nil {
			return err
		}
		return lockInboxProjects(ctx, tx, []string{project})
	})
	if err != nil {
		return model.UserIssueState{}, err
	}
	defer tx.Rollback(ctx)
	value, event, err := s.writeUserIssueStateIn(ctx, tx, actor, key, input)
	if err != nil {
		return model.UserIssueState{}, err
	}
	if event, err = s.AppendEvent(ctx, tx, event); err != nil {
		return model.UserIssueState{}, err
	}
	if err := last(tx, value, event); err != nil {
		return model.UserIssueState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return model.UserIssueState{}, err
	}
	s.Publish(ctx, event)
	return value, nil
}

func (s *Server) beginMarkInTurn(ctx context.Context, opening func(ctx context.Context, tx pgx.Tx) error) (pgx.Tx, error) {
	return s.BeginInTurn(store.WithoutTurnRequest(ctx), opening)
}

func markedIssueProject(ctx context.Context, tx pgx.Tx, key string) (string, error) {
	project, err := issues.ProjectOf(ctx, tx, key)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !core.ProjectSeen(ctx)(project) {
		return "", core.Errorf(apicode.NotFound, "issue %s not found", key)
	}
	return project, err
}

func (s *Server) writeUserIssueStateIn(ctx context.Context, tx pgx.Tx, actor model.Actor, key string, input userIssueStateInput) (model.UserIssueState, model.Event, error) {
	project, err := markedIssueProject(ctx, tx, key)
	if err != nil {
		return model.UserIssueState{}, model.Event{}, err
	}
	value := model.UserIssueState{Dismissed: []string{}}
	var encodedDismissed []byte
	err = store.LockOwnerAndRead(ctx, tx, store.ProjectOwner(project), `
		select pinned, last_read_seq, dismissed, seq
		from user_issue_state where login = $1 and issue_key = $2
	`, []any{actor.ID, key}, &value.Pinned, &value.LastReadSeq, &encodedDismissed, &value.Seq)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return model.UserIssueState{}, model.Event{}, err
	default:
		if err := json.Unmarshal(encodedDismissed, &value.Dismissed); err != nil {
			return model.UserIssueState{}, model.Event{}, err
		}
	}
	if input.Seq != nil && *input.Seq <= value.Seq {
		return model.UserIssueState{}, model.Event{}, &userStateStale{state: value}
	}
	previous := value
	if input.Pinned != nil {
		value.Pinned = *input.Pinned
	}
	if input.LastReadSeq != nil {
		value.LastReadSeq = *input.LastReadSeq
	}
	if input.Dismissed != nil {
		value.Dismissed = *input.Dismissed
	}
	if input.Seq != nil {
		value.Seq = *input.Seq
	}
	encodedDismissed, err = core.EncodeJSON(value.Dismissed)
	if err != nil {
		return model.UserIssueState{}, model.Event{}, err
	}
	changed := []string{}
	if previous.Pinned != value.Pinned {
		changed = append(changed, "pinned")
	}
	if previous.LastReadSeq != value.LastReadSeq {
		changed = append(changed, "last_read_seq")
	}
	if !slices.Equal(previous.Dismissed, value.Dismissed) {
		changed = append(changed, "dismissed")
	}
	if _, err := tx.Exec(ctx, `
		insert into user_issue_state (login, issue_key, pinned, last_read_seq, dismissed, seq)
		values ($1, $2, $3, $4, $5, $6)
		on conflict (login, issue_key) do update set
			pinned = excluded.pinned, last_read_seq = excluded.last_read_seq,
			dismissed = excluded.dismissed, seq = excluded.seq
	`, actor.ID, key, value.Pinned, value.LastReadSeq, encodedDismissed, value.Seq); err != nil {
		return model.UserIssueState{}, model.Event{}, err
	}
	return value, model.UserStateUpdated.New(
		model.Event{ProjectKey: &project}, actor, model.UserStateEventPayload{Login: actor.ID, State: &value, Changed: changed},
	), nil
}

const agentStateCutoffSkew = time.Minute

func (s *Server) getUserAgentState(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	states, err := s.LoadUserAgentStates(r.Context(), s.Deps.Store.Pool, actor.ID, nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, states)
}

func checkAgentStateCutoff(now time.Time, name string, value *string) error {
	if value == nil {
		return nil
	}
	parsed, err := time.Parse(time.RFC3339, *value)
	if err != nil {
		return core.Errorf(apicode.InvalidState, "%s must be an RFC3339 timestamp", name)
	}
	if parsed.After(now.Add(agentStateCutoffSkew)) {
		return core.Errorf(apicode.InvalidState, "%s must not be in the future", name)
	}
	return nil
}

func capCutoffs(ctx context.Context, tx pgx.Tx, cutoffs ...*string) error {
	var given []*string
	var asked, capped []string
	for _, cutoff := range cutoffs {
		if cutoff != nil {
			given, asked = append(given, cutoff), append(asked, *cutoff)
		}
	}
	if len(given) == 0 {
		return nil
	}
	if err := tx.QueryRow(ctx, `
		select array(
			select least(asked.cutoff::timestamptz, now())::text
			from unnest($1::text[]) with ordinality as asked(cutoff, position) order by asked.position
		)
	`, asked).Scan(&capped); err != nil {
		return fmt.Errorf("read the time that a mark reaches to: %w", err)
	}
	for position, cutoff := range given {
		*cutoff = capped[position]
	}
	return nil
}

type userAgentStateInput struct {
	ClearedBefore *string  `json:"cleared_before"`
	ReadThrough   *string  `json:"read_through"`
	ReadReplies   []string `json:"read_replies"`
	Pinned        *bool    `json:"pinned"`
}

func userAgentStateEvent(actor model.Actor, sessionID string) model.Event {
	return model.UserAgentStateUpdated.New(model.Event{}, actor, model.UserAgentStateEventPayload{Login: actor.ID, SessionID: sessionID})
}

func (s *Server) putUserAgentState(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input userAgentStateInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	write, err := parseUserAgentStateInput(s.Clock().Now(), r.PathValue("session_id"), input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	state, err := s.writeUserAgentState(r.Context(), actor, r.PathValue("session_id"), write, func(tx pgx.Tx, state UserAgentState, event model.Event) error {
		return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: state, Events: []model.Event{event}})
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, state)
}

func (s *Server) writeUserAgentState(
	ctx context.Context, actor model.Actor, sessionID string, write userAgentStateWrite,
	last func(pgx.Tx, UserAgentState, model.Event) error,
) (UserAgentState, error) {
	tx, err := s.beginMarkInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := capCutoffs(ctx, tx, write.clearedBefore, write.readThrough); err != nil {
			return err
		}
		return core.LockPersonMarks(ctx, tx, model.CanonicalLogin(actor.ID), core.MarksAlone)
	})
	if err != nil {
		return UserAgentState{}, err
	}
	defer tx.Rollback(ctx)
	announce, err := s.writeUserAgentStateIn(ctx, tx, actor, sessionID, write)
	if err != nil {
		return UserAgentState{}, err
	}
	if !announce {
		if err := tx.Rollback(ctx); err != nil {
			return UserAgentState{}, err
		}
		states, err := s.LoadUserAgentStates(ctx, s.Deps.Store.Pool, actor.ID, &sessionID)
		return states[sessionID], err
	}
	event, err := s.AppendEvent(ctx, tx, userAgentStateEvent(actor, sessionID))
	if err != nil {
		return UserAgentState{}, err
	}
	states, err := s.LoadUserAgentStates(ctx, tx, actor.ID, &sessionID)
	if err != nil {
		return UserAgentState{}, err
	}
	state := states[sessionID]
	if err := last(tx, state, event); err != nil {
		return UserAgentState{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return UserAgentState{}, err
	}
	s.Publish(ctx, event)
	return state, nil
}

type userAgentStateWrite struct {
	clearedBefore, readThrough *string
	readReplies                []string
	pinned                     *bool
}

func parseUserAgentStateInput(now time.Time, sessionID string, input userAgentStateInput) (userAgentStateWrite, error) {
	if input.ClearedBefore == nil && input.ReadThrough == nil && len(input.ReadReplies) == 0 && input.Pinned == nil {
		return userAgentStateWrite{}, core.Errorf(apicode.InvalidState,
			"cleared_before, read_through, read_replies or pinned is required")
	}
	if err := checkAgentStateCutoff(now, "cleared_before", input.ClearedBefore); err != nil {
		return userAgentStateWrite{}, err
	}
	if err := checkAgentStateCutoff(now, "read_through", input.ReadThrough); err != nil {
		return userAgentStateWrite{}, err
	}
	readReplies := make([]string, 0, len(input.ReadReplies))
	for _, id := range input.ReadReplies {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return userAgentStateWrite{}, core.Errorf(apicode.InvalidState,
				"read_replies: %q is not a message id", id)
		}
		readReplies = append(readReplies, parsed.String())
	}
	slices.Sort(readReplies)
	if _, err := model.ParseRoute("session:" + sessionID); err != nil {
		return userAgentStateWrite{}, core.Errorf(apicode.InvalidState,
			"session id %q is not one Dispatch can route", sessionID)
	}
	return userAgentStateWrite{clearedBefore: input.ClearedBefore, readThrough: input.ReadThrough, readReplies: readReplies, pinned: input.Pinned}, nil
}

func requireMarkableAgent(ctx context.Context, q core.Queryer, sessionID string, readReplies []string) error {
	if err := requireMarkableSession(ctx, q, sessionID); err != nil {
		return err
	}
	return requireOwnReplies(ctx, q, sessionID, readReplies)
}

func requireMarkableSession(ctx context.Context, q core.Queryer, sessionID string) error {
	viewer, _ := core.ViewerFrom(ctx)
	if !core.ViewerHidesRows(ctx) || core.CallerAtOwnSignIn(ctx) {
		return nil
	}
	_, sees, err := core.ReadSightRow(ctx, q, routing.ProjectPathSession, core.StepPath{"session_id": sessionID}, viewer)
	if err != nil || sees {
		return err
	}
	return core.Errorf(apicode.SessionScope,
		"this request's credential does not reach session %s; the person writes their mark on it at their own sign-in", sessionID)
}

func requireOwnReplies(ctx context.Context, q core.Queryer, sessionID string, replies []string) error {
	if len(replies) == 0 {
		return nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	statement, args := core.HeldStatement(ctx, foreignReplySQL(""),
		foreignReplySQL(" and "+access.PostClause("comments", "$3")), replies, sessionID)
	var foreign string
	err := q.QueryRow(ctx, statement, args...).Scan(&foreign)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return core.Errorf(apicode.InvalidState, "read_replies: %s is not a message session %s wrote", foreign, sessionID)
}

func (s *Server) writeUserAgentStateIn(ctx context.Context, tx pgx.Tx, actor model.Actor, sessionID string, write userAgentStateWrite) (bool, error) {
	if err := requireMarkableAgent(ctx, tx, sessionID, write.readReplies); err != nil {
		return false, err
	}
	clearedBefore, readThrough, readReplies := write.clearedBefore, write.readThrough, write.readReplies
	announce := clearedBefore != nil || readThrough != nil || write.pinned != nil
	if clearedBefore != nil {
		if _, err := tx.Exec(ctx, `
			insert into user_agent_state (login, session_id, cleared_before)
			values ($1, $2, least($3::text::timestamptz, now()))
			on conflict (login, session_id) do update set cleared_before = excluded.cleared_before
		`, actor.ID, sessionID, *clearedBefore); err != nil {
			return false, err
		}
	}
	if readThrough != nil {
		if _, err := tx.Exec(ctx, `
			insert into user_agent_read (login, session_id, read_through)
			values ($1, $2, least($3::text::timestamptz, now()))
			on conflict (login, session_id) do update set
				read_through = greatest(user_agent_read.read_through, excluded.read_through)
		`, model.CanonicalLogin(actor.ID), sessionID, *readThrough); err != nil {
			return false, err
		}
	}
	if write.pinned != nil {
		pin := `delete from user_agent_pin where login = $1 and session_id = $2`
		if *write.pinned {
			pin = `
				insert into user_agent_pin (login, session_id, pinned_at)
				values ($1, $2, now())
				on conflict (login, session_id) do update set pinned_at = excluded.pinned_at
			`
		}
		if _, err := tx.Exec(ctx, pin, model.CanonicalLogin(actor.ID), sessionID); err != nil {
			return false, err
		}
	}
	if len(readReplies) > 0 {
		inserted, err := tx.Exec(ctx, `
			insert into user_agent_reply_read (login, session_id, reply_id)
			select $1, $2, wanted.id
			from unnest($3::uuid[]) with ordinality as wanted(id, position)
			where not exists (
				select 1 from comments
				join user_agent_read on user_agent_read.login = $1 and user_agent_read.session_id = $2
				where comments.id = wanted.id and comments.created_at <= user_agent_read.read_through
			)
			order by wanted.position
			on conflict do nothing
		`, model.CanonicalLogin(actor.ID), sessionID, readReplies)
		if err != nil {
			return false, err
		}
		announce = announce || inserted.RowsAffected() > 0
	}
	if readThrough != nil {
		if err := pruneAgentReplies(ctx, tx, model.CanonicalLogin(actor.ID), []string{sessionID}); err != nil {
			return false, err
		}
	}
	return announce, nil
}

func foreignReplySQL(seen string) string {
	return `
		select wanted.id::text from unnest($1::uuid[]) as wanted(id)
		where not exists (
			select 1 from comments
			where comments.id = wanted.id
			  and comments.author->>'kind' = 'session' and comments.author->>'id' = $2` + seen + `
		)
		limit 1`
}

const (
	agentReplyIsCovered = `user_agent_reply_read.login = $1 and user_agent_reply_read.session_id = any($2::text[])
		and user_agent_read.login = $1 and user_agent_read.session_id = user_agent_reply_read.session_id
		and comments.id = user_agent_reply_read.reply_id
		and comments.created_at <= user_agent_read.read_through`

	lockCoveredAgentReplies = `
	select 1 from user_agent_reply_read, comments, user_agent_read
	where ` + agentReplyIsCovered + `
	order by user_agent_reply_read.reply_id
	for no key update of user_agent_reply_read`

	deleteCoveredAgentReplies = `
	delete from user_agent_reply_read using comments, user_agent_read
	where ` + agentReplyIsCovered
)

func pruneAgentReplies(ctx context.Context, tx pgx.Tx, login string, sessions []string) error {
	if _, err := store.LockRows(ctx, tx, lockCoveredAgentReplies, login, sessions); err != nil {
		return fmt.Errorf("lock the agent replies the read marks cover: %w", err)
	}
	if _, err := tx.Exec(ctx, deleteCoveredAgentReplies, login, sessions); err != nil {
		return fmt.Errorf("prune the agent replies the read marks cover: %w", err)
	}
	return nil
}

type UserAgentState struct {
	ClearedBefore *string `json:"cleared_before,omitempty"`
	ReadThrough   *string `json:"read_through,omitempty"`
	UnreadReplies int     `json:"unread_replies"`
	PinnedAt      *string `json:"pinned_at,omitempty"`
}

type UserAgentStates map[string]UserAgentState

var everyUserAgentStates, seenUserAgentStates = userAgentStatesQuery(""), userAgentStatesQuery("$4")

func userAgentStatesQuery(viewer string) string {
	return `
	with` + core.UnreadDirectRepliesCTE(viewer) + `,
	unread as (
		select session_id, count(*)::int as unread from unread_direct_replies group by session_id
	),
	pinned as (
		select session_id, pinned_at from user_agent_pin
		where login = $1 and ($3::text is null or session_id = $3::text)
	)
	select coalesce(direct_marks.session_id, unread.session_id, pinned.session_id),
	       direct_marks.cleared_before, direct_marks.read_through,
	       coalesce(unread.unread, 0), pinned.pinned_at
	from direct_marks
	full join unread on unread.session_id = direct_marks.session_id
	full join pinned on pinned.session_id = coalesce(direct_marks.session_id, unread.session_id)
	order by 1
`
}

func (s *Server) LoadUserAgentStates(ctx context.Context, q core.Queryer, login string, sessionID *string) (UserAgentStates, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	statement, args := everyUserAgentStates, core.UnreadDirectRepliesArgs(login, sessionID)
	if !access.SeesEveryRow(viewer) {
		statement, args = seenUserAgentStates, append(args, access.VisibilityArgument(viewer))
	}
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := UserAgentStates{}
	for rows.Next() {
		var session string
		var clearedBefore, readThrough, pinnedAt *time.Time
		var state UserAgentState
		if err := rows.Scan(&session, &clearedBefore, &readThrough, &state.UnreadReplies, &pinnedAt); err != nil {
			return nil, err
		}
		state.ClearedBefore = apiform.TimestampPtr(clearedBefore)
		state.ReadThrough = apiform.TimestampPtr(readThrough)
		state.PinnedAt = apiform.TimestampPtr(pinnedAt)
		states[session] = state
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return s.LeaveOutUnseenAgents(ctx, q, states)
}
