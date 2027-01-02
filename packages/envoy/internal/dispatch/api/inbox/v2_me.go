package inbox

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	threadMissingRefusal   = apicode.Refusal{Condition: apicode.ThreadMissing, Code: apicode.ThreadNotFound}
	markKindUnknownRefusal = apicode.Refusal{Condition: apicode.MarkKindUnknown, Code: apicode.InvalidKind}
)

func markTargetRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal, threadMissingRefusal,
		conversationkit.MessageMissingRefusal, core.AskMissingRefusal,
	}
}

func markWriteRefusals() []apicode.Refusal {
	return append(markTargetRefusals(),
		apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
		apicode.Refusal{Condition: apicode.MarkStateInvalid, Code: apicode.InvalidState},
		apicode.Refusal{Condition: apicode.SnoozeInvalid, Code: apicode.SnoozeInput},
		apicode.Refusal{Condition: apicode.RevisionMoved, Code: apicode.PreconditionFailed},
		apicode.Refusal{Condition: apicode.RevisionMissing, Code: apicode.PreconditionRequired},
		apicode.Refusal{Condition: apicode.MarkSessionUnread, Code: apicode.SessionScope},
	)
}

var markKinds = []string{"issue", "agent", "artifact", "thread", "message", "ask", "answer"}

var MarkArms = map[string]reflect.Type{
	"issue":    reflect.TypeFor[issueMarkV2Input](),
	"agent":    reflect.TypeFor[agentMarkV2Input](),
	"artifact": reflect.TypeFor[artifactMarkV2Input](),
	"thread":   reflect.TypeFor[threadMarkV2Input](),
	"message":  reflect.TypeFor[messageMarkV2Input](),
	"ask":      reflect.TypeFor[AskMarkV2Input](),
}

var MarkItemArms = func() map[string]reflect.Type {
	arms := maps.Clone(MarkArms)
	arms["answer"] = reflect.TypeFor[answerMarkV2Input]()
	return arms
}()

var markMemberKinds = func() map[string][]string {
	kinds := map[string][]string{}
	for _, kind := range markKinds {
		core.EachDeclaredMember(MarkItemArms[kind], func(member string, _ reflect.Type) {
			kinds[member] = append(kinds[member], kind)
		})
	}
	return kinds
}()

const markText = "A mark is the caller's own state on one object, a field that is null left " +
	"out: issue (id an issue key), pinned_items the issue's pinned items, each the kind and the id of " +
	"an ask, a comment, an event or a handoff, a message under the kind comment; agent (id a session) {cleared_before, read_through, unread_replies, pinned, pinned_at}, " +
	"unread_replies the session's replies to the caller's direct messages newer than both marks and not read by id; " +
	"artifact (id an artifact); thread (id an ask, or the root of a comment or an issue " +
	"message thread), a row only for a thread the caller wrote in or was mentioned in; " +
	"message (id the root of a direct conversation); ask snoozed_until"

const answerMarkText = "answer (id the answer_event_id that GET /api/v2/me/answers carries on the answer) " +
	"{agreed, agreed_at, answer_at, ask_id, current, through_token}, current whether the ask still holds the answer that the " +
	"caller agreed with, left out where agreed is false, and through_token the token or the session through which an agent " +
	"agreed, left out where the person did it in the browser. An answer that was recorded more than once is one mark: each of " +
	"its ids names it, and its row carries the first"

const answerMarkWriteText = "answer, in items alone, agreed: true marks the caller's agreement with the answer and false takes " +
	"the mark off. An id that names no answer of an ask that the caller reads is 404 ANSWER_NOT_FOUND, and an answer that its ask " +
	"no longer holds is 409 ASK_ANSWER_CHANGED. An agent's agreement does not replace the one that the person made in the " +
	"browser, and an agent does not take that one off: the mark stays, updated does not count it, and kept, which is left out " +
	"while it is empty, names it as {kind, id}, the id as the item sent it. "

const hiddenAgentMarkText = "While a project is private, only the person's own sign-in writes the mark of an agent " +
	"session that the credential does not read: any other credential gets 403 SESSION_SCOPE, whether or not the " +
	"session exists."

const markWriteText = "issue: each field replaces the stored " +
	"one (last_read_seq from 0 to 2147483647, the largest event position the store holds), and a seq not above the " +
	"stored one is 409 PRECONDITION_FAILED with the stored mark as " +
	"state; every write appends user_state.updated. agent, " +
	"at least one: cleared_before replaces, read_through moves forward only, each RFC3339 and no more than a minute " +
	"ahead of the server, read_replies marks the session's own replies read by id, and pinned pins the session to the " +
	"caller's sidebar or unpins it. " + hiddenAgentMarkText + " artifact read_version: replaces, from 0 to 2147483647 (the largest version " +
	"number the store holds). thread, at least one of " +
	"read_through, dismissed and muted: read_through moves forward only, and dismissed true, which takes the version " +
	"GET /api/v2/me/threads answered for the thread, takes it out of the Inbox and marks it read only while that " +
	"version is still the thread's, so a dismissal buries no write nobody has read; dismissed false puts it back. " +
	"muted true, which takes that version too, dismisses a Reply thread and keeps it dismissed and read through " +
	"later writes, and an ask waiting on the caller takes no mute; muted false ends the mute and leaves the thread " +
	"dismissed, dismissed false ends it too, and muted true beside dismissed false is 400 INVALID_INPUT. " +
	"message: dismissed true, which takes the newest session reply and the " +
	"unread replies the page drew in the thread, takes it out of the Inbox only while those are still the thread's; " +
	"dismissed false puts it back. A dismissed true or a muted true without the version, the newest reply or the unread " +
	"replies that its kind takes is 428 PRECONDITION_REQUIRED, and the text names the field that is missing. " +
	"ask snoozed_until: an RFC3339 time in the future replaces the snooze, and null " +
	"un-snoozes. A field that only the marks of other kinds take is 400 INVALID_INPUT, which names it and those kinds, and so is a " +
	"pinned item of an unknown kind or without an id. A field that no kind takes is ignored. A value its field refuses is 400 INVALID_STATE, but " +
	"an issue mark's actor naming a session other than the one the credential proved, or, where it proved none, one that now acts for another person or a Legion daemon's, 403 " +
	"ACTOR_SESSION_MISMATCH, and a snooze that is missing, malformed or not in the future 400 SNOOZE_INPUT."

func v2MarkIDs() *routing.IDRoute {
	return &routing.IDRoute{Reason: "a mark's target by its kind: an issue key, a session, or the id of an artifact, a thread, a message or an ask"}
}

type markStaleV2 struct {
	Code  string `json:"code"`
	Error string `json:"error"`
	State MarkV2 `json:"state"`
}

type markUpdatesV2 struct {
	Updated int               `json:"updated"`
	Kept    []keptAgreementV2 `json:"kept,omitempty"`
}

type keptAgreementV2 struct {
	Kind string `json:"kind" enum:"answer"`
	ID   string `json:"id"`
}

type (
	issueMarkV2Input struct {
		Pinned      *bool           `json:"pinned"`
		LastReadSeq *int            `json:"last_read_seq"`
		PinnedItems *[]pinnedItemV2 `json:"pinned_items"`
		Seq         *int64          `json:"seq"`
		Actor       *model.Actor    `json:"actor"`
	}
	agentMarkV2Input    userAgentStateInput
	artifactMarkV2Input struct {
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
	answerMarkV2Input struct {
		Agreed *bool `json:"agreed" required:"true" nullable:"false"`
	}
)

var _ routing.SessionAddressing = agentMarkV2Input{}

func (agentMarkV2Input) SessionsAddressed(r *http.Request) []string {
	return []string{r.PathValue("id")}
}

type marksPatchV2Query struct {
	Type []string `query:"type,comma" enum:"question,decision,approval,comment,check-in,message,agent"`
}

type marksPatchV2Input struct {
	Items  []MarkItemV2        `json:"items" nullable:"false"`
	Filter *inboxThreadFilters `json:"filter"`
	Set    *markSetV2          `json:"set"`
}

var _ routing.SessionAddressing = marksPatchV2Input{}

func (body marksPatchV2Input) SessionsAddressed(*http.Request) []string {
	var sessions []string
	for _, item := range body.Items {
		if item.Kind == "agent" && item.ID != "" {
			sessions = append(sessions, item.ID)
		}
	}
	return sessions
}

type MarkItemV2 struct {
	Kind    string `json:"kind" required:"true" enum:"issue,agent,artifact,thread,message,ask,answer"`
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
	Kind           *string  `query:"kind" enum:"issue,agent,artifact,thread,message,ask,answer"`
	IDs            []string `query:"ids,comma"`
	Has            []string `query:"has,comma" enum:"pinned,unread_replies"`
}

func (query markListV2Query) kinds() []string {
	kinds := markKinds
	if query.Kind != nil {
		kinds = []string{*query.Kind}
	}
	if len(query.Has) == 0 {
		return kinds
	}
	return slices.DeleteFunc(slices.Clone(kinds), func(kind string) bool {
		return kind != "agent" && (kind != "issue" || !slices.Contains(query.Has, "pinned"))
	})
}

func (mark MarkV2) holdsAny(has []string) bool {
	return slices.Contains(has, "pinned") && mark.Pinned != nil && *mark.Pinned ||
		slices.Contains(has, "unread_replies") && mark.UnreadReplies != nil && *mark.UnreadReplies > 0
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
	threadHeldSQL  = `select exists (` + threadsHeld(`= $1`) + `)`
	threadSeenSQL  = `select exists (` + threadsSeen(`= $1`) + `)`
	messageSeenSQL = `select exists (select 1 from comments c where c.id = $1 and ` + core.MarkedMessageSeen("c", "$2") + `)`
)

func (s *Server) requireThreadV2(w http.ResponseWriter, r *http.Request, id, sent string) bool {
	statement, viewer := core.HeldStatement(r.Context(), threadHeldSQL, threadSeenSQL)
	return s.requireSeen(w, r, id, "thread", statement,
		core.Errorf(apicode.ThreadNotFound, "%s", core.NoThreadText(sent)), viewer)
}

func (s *Server) requireMarkedMessage(w http.ResponseWriter, r *http.Request, id, sent string) bool {
	statement, viewer := core.HeldStatement(r.Context(), core.CommentHeldSQL, messageSeenSQL)
	return s.requireSeen(w, r, id, "message", statement, conversationkit.MissingMessageV2(sent), viewer)
}

func (s *Server) requireListedDocument(w http.ResponseWriter, r *http.Request, id, sent string) bool {
	_, err := documentkit.LoadLiveArtifactRowByID(r.Context(), s.Deps.Store.Pool, id)
	var deleted *core.ArtifactDeletedRefusal
	switch {
	case err == nil:
		return true
	case errors.As(err, &deleted):
		w.Header().Set("Cache-Control", "no-store")
		err = core.Errorf(apicode.ArtifactDeleted, "the artifact with the id %s was deleted", sent)
	case documentkit.IsArtifactNotFound(err):
		err = core.Errorf(apicode.ArtifactNotFound, "no artifact has the id %s", sent)
	}
	s.WriteHandlerError(w, r, err)
	return false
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

func (s *Server) requireMarkTarget(w http.ResponseWriter, r *http.Request, target markTarget) bool {
	switch target.kind {
	case "issue":
		return s.RequireIssueV2(w, r, target.id)
	case "agent":
		return true
	case "artifact":
		if target.listed {
			return s.requireListedDocument(w, r, target.id, target.sent)
		}
		return documentkit.Of(s.Server).RequireArtifactV2(w, r, target.id)
	case "thread":
		return s.requireThreadV2(w, r, target.id, target.sent)
	case "message":
		return s.requireMarkedMessage(w, r, target.id, target.sent)
	case "ask":
		held, err := s.AskReads().Held(r.Context(), target.id)
		if err == nil && !held {
			err = askroutes.NoAsk(target.sent)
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
	marks, total := []MarkV2{}, 0
	for _, kind := range query.kinds() {
		page, held, err := s.listedMarks(r, actor, kind, query, query.Limit-len(marks), max(query.Offset-total, 0))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		marks, total = append(marks, page...), total+held
	}
	routing.WriteJSON(w, http.StatusOK, core.NewPage(marks, total, query.PageQuery))
}

func (s *Server) listedMarks(r *http.Request, actor model.Actor, kind string, query markListV2Query, limit, offset int) ([]MarkV2, int, error) {
	if len(query.IDs) == 0 {
		return s.marksPage(r.Context(), actor, kind, nil, query.Has, limit, offset)
	}
	targets, err := s.markTargetsNamed(r, kind, query.IDs)
	if err != nil {
		return nil, 0, err
	}
	if query.Kind == nil {
		return s.marksPage(r.Context(), actor, kind, targets.ids, query.Has, limit, offset)
	}
	marks, err := s.marksOfTargets(r.Context(), actor, kind, targets, query.Has)
	return cutMarks(marks, limit, offset), len(marks), err
}

func (s *Server) getMarkV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	kind, id := r.PathValue("kind"), r.PathValue("id")
	if !s.requireMarkTarget(w, r, markTarget{kind: kind, id: id, sent: id}) {
		return
	}
	mark, err := s.MarkOf(r.Context(), actor, kind, id)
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
	if _, ok := s.writeMarks(w, r, actor, writes); !ok {
		return
	}
	mark, err := s.MarkOf(r.Context(), actor, r.PathValue("kind"), r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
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
	var updated markUpdatesV2
	switch {
	case len(writes) > 0:
		if updated, ok = s.writeMarks(w, r, actor, writes); !ok {
			return
		}
	case body.Set == nil:
		core.WriteError(w, r, apicode.InvalidInput, "name items, or a filter with set: set is what the narrowing's threads take")
		return
	default:
		if updated.Updated, ok = s.patchMarksByFilter(w, r, actor, core.V2Query[marksPatchV2Query](r).Type, body.Filter, *body.Set); !ok {
			return
		}
	}
	routing.WriteJSON(w, http.StatusOK, updated)
}

type markTarget struct {
	kind, id, sent string
	listed         bool
}

//carry:part mark_writes.go

//carry:part mark_write_plans.go

//carry:part mark_reads.go
