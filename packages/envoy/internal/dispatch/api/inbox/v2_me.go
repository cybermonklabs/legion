package inbox

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	threadMissingRefusal = apicode.Refusal{Condition: apicode.ThreadMissing, Code: apicode.ThreadNotFound}
)

func markTargetRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal, threadMissingRefusal,
		conversationkit.MessageMissingRefusal, core.AskMissingRefusal,
		{Condition: apicode.MarkKindUnknown, Code: apicode.InvalidKind},
	}
}

func markWriteRefusals() []apicode.Refusal {
	return append(markTargetRefusals(),
		apicode.Refusal{Condition: apicode.MarkStateInvalid, Code: apicode.InvalidState},
		apicode.Refusal{Condition: apicode.SnoozeInvalid, Code: apicode.SnoozeInput},
		apicode.Refusal{Condition: apicode.MarkStateMoved, Code: apicode.StateStale},
		apicode.Refusal{Condition: apicode.MarkSessionUnread, Code: apicode.SessionScope},
	)
}

var markKinds = []string{"issue", "agent", "document", "thread", "message", "ask"}

var MarkArms = map[string]reflect.Type{
	"issue":    reflect.TypeFor[issueMarkV2Input](),
	"agent":    reflect.TypeFor[agentMarkV2Input](),
	"document": reflect.TypeFor[documentMarkV2Input](),
	"thread":   reflect.TypeFor[threadMarkV2Input](),
	"message":  reflect.TypeFor[messageMarkV2Input](),
	"ask":      reflect.TypeFor[AskMarkV2Input](),
}

const markText = "A mark is the caller's own state on one object, a field that is null left " +
	"out: issue (id an issue key), pinned_items the markers of the issue's " +
	"pinned items; agent (id a session) {cleared_before, read_through, unread_replies, pinned, pinned_at}, " +
	"unread_replies the session's replies to the caller's direct messages newer than both marks and not read by id; " +
	"document (id a document); thread (id an ask, or the root of a comment or an issue " +
	"message thread), a row only for a thread the caller wrote in or was mentioned in; " +
	"message (id the root of a direct conversation); ask snoozed_until"

const hiddenAgentMarkText = "While a project is private, only the person's own sign-in writes the mark of an agent " +
	"session that the credential does not read: any other credential gets 403 SESSION_SCOPE, whether or not the " +
	"session exists."

const markWriteText = "issue: each field replaces the stored " +
	"one (last_read_seq from 0 to 2147483647, the largest event position the store holds), and a seq not above the " +
	"stored one is 409 STATE_STALE with the stored mark as " +
	"state; every write appends user_state.updated. agent, " +
	"at least one: cleared_before replaces, read_through moves forward only, each RFC3339 and no more than a minute " +
	"ahead of the server, read_replies marks the session's own replies read by id, and pinned pins the session to the " +
	"caller's sidebar or unpins it. " + hiddenAgentMarkText + " document read_version: replaces, from 0 to 2147483647 (the largest version " +
	"number the store holds). thread, at least one of " +
	"read_through, dismissed and muted: read_through moves forward only, and dismissed true, which takes the version " +
	"GET /api/v2/me/threads answered for the thread, takes it out of the Inbox and marks it read only while that " +
	"version is still the thread's, so a dismissal buries no write nobody has read; dismissed false puts it back. " +
	"muted true, which takes that version too, dismisses a Reply thread and keeps it dismissed and read through " +
	"later writes, and an ask waiting on the caller takes no mute; muted false ends the mute and leaves the thread " +
	"dismissed, dismissed false ends it too, and muted true beside dismissed false is 400 INVALID_STATE. " +
	"message: dismissed true, which takes the newest session reply and the " +
	"unread replies the page drew in the thread, takes it out of the Inbox only while those are still the thread's; " +
	"dismissed false puts it back. ask snoozed_until: an RFC3339 time in the future replaces the snooze, and null " +
	"un-snoozes. A field of the wrong JSON type is 400 INVALID_JSON, a value its field refuses 400 INVALID_STATE, but " +
	"an issue mark's actor naming a session other than the one the credential proved, or, where it proved none, one that now acts for another person or a Legion daemon's, 403 " +
	"ACTOR_SESSION_MISMATCH, and a snooze that is missing, malformed or not in the future 400 SNOOZE_INPUT."

func v2MarkIDs() *routing.IDRoute {
	return &routing.IDRoute{Reason: "a mark's target by its kind: an issue key, a session, or the id of a document, a thread, a message or an ask"}
}

type markStaleV2 struct {
	Code  string `json:"code"`
	Error string `json:"error"`
	State MarkV2 `json:"state"`
}

type markUpdatesV2 struct {
	Updated int `json:"updated"`
}

type (
	issueMarkV2Input struct {
		Pinned      *bool        `json:"pinned"`
		LastReadSeq *int         `json:"last_read_seq"`
		PinnedItems *[]string    `json:"pinned_items"`
		Seq         *int64       `json:"seq"`
		Actor       *model.Actor `json:"actor"`
	}
	agentMarkV2Input    userAgentStateInput
	documentMarkV2Input struct {
		ReadVersion *int `json:"read_version"`
	}
	threadMarkV2Input struct {
		ReadThrough *string `json:"read_through"`
		Dismissed   *bool   `json:"dismissed"`
		Muted       *bool   `json:"muted"`
		Version     *int64  `json:"version"`
	}
	messageMarkV2Input struct {
		Dismissed     *bool     `json:"dismissed"`
		NewestReply   *string   `json:"newest_reply"`
		UnreadReplies *[]string `json:"unread_replies"`
	}
	AskMarkV2Input struct {
		SnoozedUntil json.RawMessage `json:"snoozed_until" required:"true"`
	}
)

var _ routing.SessionAddressing = agentMarkV2Input{}

func (agentMarkV2Input) SessionsAddressed(r *http.Request) []string {
	return []string{r.PathValue("id")}
}

type marksPatchV2Input struct {
	Items  []MarkItemV2        `json:"items"`
	Filter *inboxThreadFilters `json:"filter"`
	Set    *markSetV2          `json:"set"`
}

var _ routing.SessionAddressing = marksPatchV2Input{}

func (body marksPatchV2Input) SessionsAddressed(*http.Request) []string {
	var sessions []string
	for _, item := range body.Items {
		if item.Kind == "agent" {
			sessions = append(sessions, item.ID)
		}
	}
	return sessions
}

type MarkItemV2 struct {
	Kind    string `json:"kind" required:"true" enum:"issue,agent,document,thread,message,ask"`
	ID      string `json:"id" required:"true"`
	members json.RawMessage
}

func (item *MarkItemV2) UnmarshalJSON(data []byte) error {
	var head struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	item.Kind, item.ID, item.members = head.Kind, head.ID, slices.Clone(data)
	return nil
}

type markSetV2 struct {
	ReadThrough      *string `json:"read_through"`
	DismissedThrough *string `json:"dismissed_through"`
	Dismissed        *bool   `json:"dismissed"`
}

type markListV2Query struct {
	core.PageQuery `dispatch:"private"`
	Kind           *string  `query:"kind" enum:"issue,agent,document,thread,message,ask"`
	ID             []string `query:"id"`
}

func markTargetID(kind, id string) string {
	if kind == "issue" || kind == "agent" {
		return id
	}
	if parsed, err := uuid.Parse(id); err == nil {
		return parsed.String()
	}
	return id
}

var (
	threadHeldSQL = `
		select exists (select 1 from ` + askrows.Judged(askrows.ID) + ` a where a.id = $1)
		    or exists (select 1 from comments where id = $1 and ask_id is null and reply_to is null)`
	threadSeenSQL = `
		select exists (select 1 from ` + askrows.Seen("$2", askrows.ID) + ` a where a.id = $1)
		    or exists (select 1 from comments c where c.id = $1 and c.ask_id is null and c.reply_to is null
		         and ` + access.ConversationClause("c", "$2") + `)`
	messageSeenSQL = `select exists (select 1 from comments c where c.id = $1 and ` + core.MarkedMessageSeen("c", "$2") + `)`
)

func (s *Server) requireThreadV2(w http.ResponseWriter, r *http.Request, id string) bool {
	statement, viewer := core.HeldStatement(r.Context(), threadHeldSQL, threadSeenSQL)
	return s.requireSeen(w, r, id, "thread", statement,
		core.Errorf(apicode.ThreadNotFound, "%s", core.NoThreadText(id)), viewer)
}

func (s *Server) requireMarkedMessage(w http.ResponseWriter, r *http.Request, id string) bool {
	statement, viewer := core.HeldStatement(r.Context(), core.CommentHeldSQL, messageSeenSQL)
	return s.requireSeen(w, r, id, "message", statement, conversationkit.MissingMessageV2(id), viewer)
}

func (s *Server) requireSeen(w http.ResponseWriter, r *http.Request, id, what, statement string, missing error, viewer []any) bool {
	stop := core.AuthTimeOf(r.Context()).Span()
	held, err := conversationkit.HeldV2(r.Context(), s.Database(), id, what, statement, viewer...)
	stop()
	if err == nil && !held {
		err = missing
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return err == nil
}

func (s *Server) requireMarkTarget(w http.ResponseWriter, r *http.Request, kind, id string) bool {
	switch kind {
	case "issue":
		return s.RequireIssueV2(w, r, id)
	case "agent":
		return true
	case "document":
		return documentkit.Of(s.Server).RequireArtifactV2(w, r, id)
	case "thread":
		return s.requireThreadV2(w, r, id)
	case "message":
		return s.requireMarkedMessage(w, r, id)
	case "ask":
		held, err := s.AskReads().Held(r.Context(), id)
		if err == nil && !held {
			err = askroutes.NoAsk(id)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
		}
		return err == nil
	}
	core.WriteError(w, r, apicode.InvalidKind, "kind must be one of "+strings.Join(slices.Sorted(maps.Keys(MarkArms)), ", "))
	return false
}

func (s *Server) listMarksV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	query := core.V2Query[markListV2Query](r)
	kinds := markKinds
	if query.Kind != nil {
		kinds = []string{*query.Kind}
	}
	marks, total := []MarkV2{}, 0
	for _, kind := range kinds {
		var ids []string
		for _, id := range query.ID {
			ids = append(ids, markTargetID(kind, id))
		}
		page, held, err := s.marksPage(r.Context(), s.Deps.Store.Pool, actor, kind, ids, query.Limit-len(marks), max(query.Offset-total, 0))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		marks, total = append(marks, page...), total+held
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(marks, total, query.PageQuery))
}

func (s *Server) getMarkV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	kind, id := r.PathValue("kind"), r.PathValue("id")
	if !s.requireMarkTarget(w, r, kind, id) {
		return
	}
	mark, err := s.MarkOf(r.Context(), s.Deps.Store.Pool, actor, kind, id)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, mark)
}

func (s *Server) patchMarkV2(w http.ResponseWriter, r *http.Request) {
	r, actor, writes, ok := s.requestedMarks(w, r)
	if !ok {
		return
	}
	var mark MarkV2
	if !s.writeMarks(w, r, actor, writes, func(tx pgx.Tx, _ int, appended []model.Event) error {
		var err error
		if mark, err = s.MarkOf(r.Context(), tx, actor, r.PathValue("kind"), r.PathValue("id")); err != nil {
			return err
		}
		return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: mark, Events: appended})
	}) {
		return
	}
	routing.WriteJSON(w, http.StatusOK, mark)
}

func (s *Server) patchMarksV2(w http.ResponseWriter, r *http.Request) {
	r, actor, writes, ok := s.requestedMarks(w, r)
	if !ok {
		return
	}
	body := core.V2Body[marksPatchV2Input](r)
	var answer markUpdatesV2
	last := func(tx pgx.Tx, updated int, appended []model.Event) error {
		answer.Updated = updated
		return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: answer, Events: appended})
	}
	switch {
	case len(writes) > 0:
		if !s.writeMarks(w, r, actor, writes, last) {
			return
		}
	case body.Set == nil:
		core.WriteError(w, r, apicode.InvalidQuery, "name items, or a filter with set: set is what the narrowing's threads take")
		return
	default:
		if !s.patchMarksByFilter(w, r, actor, body.Filter, *body.Set, last) {
			return
		}
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

//carry:part mark_writes.go

//carry:part mark_write_plans.go

//carry:part mark_reads.go
