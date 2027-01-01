package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	threadMissingRefusal = apicode.Refusal{Condition: apicode.ThreadMissing, Code: apicode.ThreadNotFound}
)

func markTargetRefusals(documentDeleted apicode.Refusal) []apicode.Refusal {
	return []apicode.Refusal{
		core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.DocumentMissingRefusal, documentDeleted, threadMissingRefusal,
		conversationkit.MessageMissingRefusal, core.AskMissingRefusal,
		{Condition: apicode.MarkKindUnknown, Code: apicode.InvalidKind},
	}
}

func markWriteRefusals(documentDeleted apicode.Refusal) []apicode.Refusal {
	return append(markTargetRefusals(documentDeleted),
		apicode.Refusal{Condition: apicode.MarkMemberForeign, Code: apicode.InvalidQuery},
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
	"no longer holds is 409 ANSWER_NOT_CURRENT. An agent's agreement does not replace the one that the person made in the " +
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
	"read_through and dismissed: read_through moves forward only, and dismissed true, which takes the version " +
	"GET /api/v2/me/threads answered for the thread, takes it out of the Inbox and marks it read only while that " +
	"version is still the thread's, so a dismissal buries no write nobody has read; dismissed false puts it back. " +
	"message: dismissed true, which takes the newest session reply and the " +
	"unread replies the page drew in the thread, takes it out of the Inbox only while those are still the thread's; " +
	"dismissed false puts it back. A dismissed true without the version, the newest reply or the unread replies that its " +
	"kind takes is 428 PRECONDITION_REQUIRED, and the text names the field that is missing. " +
	"ask snoozed_until: an RFC3339 time in the future replaces the snooze, and null " +
	"un-snoozes. A field that only the marks of other kinds take is 400 INVALID_QUERY, which names it and those kinds, and a " +
	"field that no kind takes is ignored. A field of the wrong JSON type is 400 INVALID_JSON, a value its field refuses 400 INVALID_STATE, but " +
	"an issue mark's actor naming a session other than the one the credential proved, or one that now acts for another person, 403 " +
	"ACTOR_SESSION_MISMATCH, and a snooze that is missing, malformed or not in the future 400 SNOOZE_INPUT."

func v2MarkIDs() *core.IdRoute {
	return &core.IdRoute{Reason: "a mark's target by its kind: an issue key, a session, or the id of an artifact, a thread, a message or an ask"}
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
		Agreed *bool `json:"agreed" required:"true"`
	}
)

var _ routing.SessionAddressing = agentMarkV2Input{}

func (agentMarkV2Input) SessionsAddressed(r *http.Request) []string {
	return []string{r.PathValue("id")}
}

type marksPatchV2Query struct {
	Type []string `query:"type,comma" enum:"question,decision,approval,comment,message,agent"`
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
	messageSeenSQL = `select exists (select 1 from messages m where m.id = $1 and ` + core.MarkedMessageSeen("m", "$2") + `)`
)

func (s *Server) requireThreadV2(w http.ResponseWriter, r *http.Request, id, sent string) bool {
	statement, viewer := core.HeldStatement(r.Context(), threadHeldSQL, threadSeenSQL)
	return s.requireSeen(w, r, id, "thread", statement,
		core.Errorf(apicode.ThreadNotFound, "%s", core.NoThreadText(sent)), viewer)
}

func (s *Server) requireMarkedMessage(w http.ResponseWriter, r *http.Request, id, sent string) bool {
	statement, viewer := core.HeldStatement(r.Context(), conversationkit.MessageHeldSQL, messageSeenSQL)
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
	defer core.AuthTimeOf(r.Context()).Span()()
	return conversationkit.Of(s.Server).RequireHeldV2(w, r, id, what, statement, missing, viewer...)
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
	core.WriteJSON(w, http.StatusOK, core.NewPage(marks, total, query.PageQuery))
}

func (s *Server) listedMarks(r *http.Request, actor model.Actor, kind string, query markListV2Query, limit, offset int) ([]MarkV2, int, error) {
	if len(query.IDs) == 0 {
		return s.MarksPage(r.Context(), actor, kind, nil, query.Has, limit, offset)
	}
	targets, err := s.markTargetsNamed(r, kind, query.IDs)
	if err != nil {
		return nil, 0, err
	}
	if query.Kind == nil {
		return s.MarksPage(r.Context(), actor, kind, targets.ids, query.Has, limit, offset)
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
	core.WriteJSON(w, http.StatusOK, mark)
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
	core.WriteJSON(w, http.StatusOK, mark)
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
		core.WriteError(w, r, apicode.InvalidQuery, "name items, or a filter with set: set is what the narrowing's threads take")
		return
	default:
		if updated.Updated, ok = s.patchMarksByFilter(w, r, actor, core.V2Query[marksPatchV2Query](r).Type, body.Filter, *body.Set); !ok {
			return
		}
	}
	core.WriteJSON(w, http.StatusOK, updated)
}

type markTarget struct {
	kind, id, sent string
	listed         bool
}

type markWrite struct {
	markTarget
	arm    any
	answer asks.NamedAnswer
}

func (body marksPatchV2Input) itemWrites(types []string) ([]markWrite, error) {
	if len(body.Items) > 0 && (body.Filter != nil || body.Set != nil) {
		return nil, core.Errorf(apicode.InvalidQuery, "name items, or a filter with set, not both")
	}
	if len(body.Items) > 0 && len(types) > 0 {
		return nil, core.Errorf(apicode.InvalidQuery, "type narrows the threads that a set takes: name items, or type with set, not both")
	}
	writes := make([]markWrite, 0, len(body.Items))
	named := map[string]bool{}
	for index, item := range body.Items {
		write, err := markItemWrite(index, item)
		if err != nil {
			return nil, err
		}
		if named[write.kind+"/"+write.id] {
			return nil, core.Errorf(apicode.InvalidQuery, "items names the %s mark on %s twice", write.kind, write.sent)
		}
		named[write.kind+"/"+write.id] = true
		writes = append(writes, write)
	}
	return writes, nil
}

func markItemWrite(index int, item MarkItemV2) (markWrite, error) {
	arm, known := MarkItemArms[item.Kind]
	if !known {
		return markWrite{}, core.Errorf(apicode.InvalidKind, "kind must be one of %s", strings.Join(slices.Sorted(maps.Keys(MarkItemArms)), ", "))
	}
	if item.ID == "" {
		return markWrite{}, core.Errorf(apicode.InvalidJSON, "items[%d].id is required: the id of the %s that the mark is on", index, item.Kind)
	}
	value := reflect.New(arm)
	if err := json.Unmarshal(item.members, value.Interface()); err != nil {
		return markWrite{}, core.Errorf(apicode.InvalidJSON, "the %s mark on %s: %s", item.Kind, item.ID, core.JSONFaultText(err))
	}
	if err := refuseMembersOfOtherKinds(item.Kind, item.ID, item.members); err != nil {
		return markWrite{}, err
	}
	return markWrite{
		markTarget: markTarget{kind: item.Kind, id: markTargetID(item.Kind, item.ID), sent: item.ID, listed: true},
		arm:        value.Elem().Interface(),
	}, nil
}

func refuseMembersOfOtherKinds(kind, id string, body json.RawMessage) error {
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(body, &sent); err != nil {
		return core.Errorf(apicode.InvalidJSON, "the %s mark on %s: %s", kind, id, core.JSONFaultText(err))
	}
	for _, member := range slices.Sorted(maps.Keys(markMemberKinds)) {
		kinds := markMemberKinds[member]
		if slices.Contains(kinds, kind) {
			continue
		}
		for name := range sent {
			if strings.EqualFold(name, member) {
				return core.Errorf(apicode.InvalidQuery, "the %s mark on %s: %s is a member of %s marks alone", kind, id, member, strings.Join(kinds, " and "))
			}
		}
	}
	return nil
}

type markStep func(ctx context.Context, tx pgx.Tx, held markHeld) (markUpdatesV2, []model.Event, error)

type markHeld map[string]struct{}

func markEvents(event *model.Event) (markUpdatesV2, []model.Event) {
	if event == nil {
		return markUpdatesV2{}, nil
	}
	return markUpdatesV2{Updated: 1}, []model.Event{*event}
}

type markDismissals struct {
	dismiss, restore inboxDismissRows
	read             []string
	issues, asks     []string
	answers          []asks.NamedAnswer
}

var namedRowsScope = inboxReadScope{reply: true, agent: true, priorityNone: true, projectNone: true, urgencyNone: true}

type markStale struct {
	mark MarkV2
}

func (stale *markStale) Error() string { return (&userStateStale{}).Error() }

func (s *Server) requestedMarks(w http.ResponseWriter, r *http.Request) (*http.Request, model.Actor, []markWrite, bool) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return r, actor, nil, false
	}
	var writes []markWrite
	var err error
	if kind, id := r.PathValue("kind"), r.PathValue("id"); kind != "" {
		writes = []markWrite{{markTarget: markTarget{kind: kind, id: id, sent: id}, arm: core.V2BodyArm(r)}}
		err = refuseMembersOfOtherKinds(kind, id, core.V2BodyBytes(r))
	} else if writes, err = core.V2Body[marksPatchV2Input](r).itemWrites(core.V2Query[marksPatchV2Query](r).Type); err == nil {
		r, err = s.markHiddenMarkTargets(r, writes)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return r, actor, nil, false
	}
	if err := s.nameAnswers(r, writes); err != nil {
		s.WriteHandlerError(w, r, err)
		return r, actor, nil, false
	}
	events := map[int64]bool{}
	for _, write := range writes {
		if write.kind != "answer" {
			if !s.requireMarkTarget(w, r, write.markTarget) {
				return r, actor, nil, false
			}
			continue
		}
		var err error
		switch event := write.answer.Event; {
		case event == 0:
			err = missingAnswer(write.sent)
		case events[event]:
			err = core.Errorf(apicode.InvalidQuery, "items names the answer mark on %s twice", write.sent)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return r, actor, nil, false
		}
		events[write.answer.Event] = true
	}
	return r, actor, writes, true
}

func missingAnswer(id string) error {
	return core.Errorf(apicode.AnswerNotFound, "no answer has the id %s", id)
}

func (s *Server) nameAnswers(r *http.Request, writes []markWrite) error {
	var ids []string
	for _, write := range writes {
		if write.kind == "answer" {
			ids = append(ids, write.id)
		}
	}
	answers, err := s.namedAnswers(r, ids)
	if err != nil {
		return err
	}
	for index, write := range writes {
		if event, isEvent := answerEventID(write.id); write.kind == "answer" && isEvent {
			writes[index].answer = answers[event]
		}
	}
	return nil
}

// SeesMarked is whether a repeated mark passes what a first one is asked about each target that it names. If not, it
// answers as a first one does. Both read their targets through requestedMarks: a check of the repeat's own would tell a
// hidden target from a missing one wherever the two differ.
func (s *Server) SeesMarked(w http.ResponseWriter, r *http.Request) bool {
	if !core.ViewerHidesRows(r.Context()) {
		return true
	}
	r, _, writes, ok := s.requestedMarks(w, r)
	if !ok {
		return false
	}
	for _, write := range writes {
		mark, marksAgent := write.arm.(agentMarkV2Input)
		if !marksAgent {
			continue
		}
		state, err := parseUserAgentStateInput(s.Clock().Now(), write.id, userAgentStateInput(mark))
		if err == nil {
			err = requireMarkableAgent(r.Context(), s.Database(), write.id, state.readReplies)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return false
		}
	}
	return true
}

func (s *Server) writeMarks(w http.ResponseWriter, r *http.Request, actor model.Actor, writes []markWrite) (markUpdatesV2, bool) {
	dismissals := markDismissals{
		dismiss: inboxDismissRows{seenVersions: map[string]int64{}, seenNewest: map[string]string{}},
	}
	var steps []markStep
	for _, write := range writes {
		step, ok := s.planMarkWrite(w, r, actor, write, &dismissals)
		if !ok {
			return markUpdatesV2{}, false
		}
		if step != nil {
			steps = append(steps, step)
		}
	}
	updated, events, err := s.writeMarksIn(r.Context(), actor, steps, dismissals)
	var stale *markStale
	if errors.As(err, &stale) {
		core.WriteBody(w, r, apicode.PreconditionFailed, 0, func(name string) any {
			return markStaleV2{Code: name, Error: stale.Error(), State: stale.mark}
		})
		return markUpdatesV2{}, false
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return markUpdatesV2{}, false
	}
	s.Publish(r.Context(), events...)
	return updated, true
}

func (s *Server) markHiddenMarkTargets(r *http.Request, writes []markWrite) (*http.Request, error) {
	var documents, asks, issues []string
	for _, write := range writes {
		canonical, ok := access.CanonicalID(write.id)
		switch {
		case write.kind == "issue":
			issues = append(issues, write.id)
		case !ok:
		case write.kind == "artifact":
			documents = append(documents, canonical)
		case write.kind == "ask", write.kind == "thread":
			asks = append(asks, canonical)
		}
	}
	r, err := (&apiaccess.Server{Server: s.Server}).MarkHiddenTargets(r, documents, asks)
	if err != nil {
		return r, err
	}
	hidden, err := core.HiddenIssueKeys(r.Context(), s.Deps.Store.Pool, issues)
	if err != nil || len(hidden) == 0 {
		return r, err
	}
	return apiaccess.MarkHidden(r, nil, slices.Sorted(maps.Keys(hidden))), nil
}

func (s *Server) writeMarksIn(ctx context.Context, actor model.Actor, steps []markStep, dismissals markDismissals) (markUpdatesV2, []model.Event, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return markUpdatesV2{}, nil, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, s.boundInboxStatements()); err != nil {
		return markUpdatesV2{}, nil, fmt.Errorf("bound the marks' statements: %w", err)
	}
	login := model.CanonicalLogin(actor.ID)
	if err := core.LockPersonMarks(ctx, tx, login, core.MarksAlone); err != nil {
		return markUpdatesV2{}, nil, err
	}
	for _, rows := range []*inboxDismissRows{&dismissals.dismiss, &dismissals.restore} {
		slices.Sort(rows.threads)
		slices.Sort(rows.roots)
		slices.Sort(rows.seenUnread)
		rows.seenUnread = slices.Compact(rows.seenUnread)
	}
	asked := dismissals.dismiss.named() || dismissals.restore.named()
	threads := slices.Concat(dismissals.read, dismissals.dismiss.threads, dismissals.restore.threads)
	slices.Sort(threads)
	threads = slices.Compact(threads)
	owners := store.LockOwnersShared
	if len(dismissals.read) > 0 {
		owners = store.LockOwners
	}
	scope := namedRowsScope
	if scope.credential, err = core.CredentialArgumentIn(ctx); err != nil {
		return markUpdatesV2{}, nil, err
	}
	held, roots, err := lockMarkThreads(ctx, tx, actor, login, threads, dismissals.dismiss.roots, dismissals.answers, scope.credential, owners)
	if err != nil {
		return markUpdatesV2{}, nil, err
	}
	for _, rows := range []*inboxDismissRows{&dismissals.dismiss, &dismissals.restore} {
		rows.threads = slices.DeleteFunc(rows.threads, func(thread string) bool {
			_, taken := held[thread]
			return !taken
		})
	}
	dismissals.dismiss.roots = roots
	var updated markUpdatesV2
	dismissed := 0
	var events []model.Event
	for _, pass := range []struct {
		rows    inboxDismissRows
		restore bool
	}{{dismissals.dismiss, false}, {dismissals.restore, true}} {
		if !pass.rows.named() {
			continue
		}
		changed, newlyDismissed, announced, err := s.dismissInboxThreadsIn(ctx, tx, actor,
			inboxDismissPlanOf(inboxDismissRequest{Restore: pass.restore}), pass.rows, scope)
		if err != nil {
			return markUpdatesV2{}, nil, err
		}
		dismissed += newlyDismissed
		updated.Updated += changed
		events = append(events, announced...)
	}
	if err := lockMarkProjects(ctx, tx, login, dismissals.issues, dismissals.asks, threads); err != nil {
		return markUpdatesV2{}, nil, err
	}
	for _, step := range steps {
		changed, announced, err := step(ctx, tx, held)
		if err != nil {
			return markUpdatesV2{}, nil, err
		}
		updated.Updated += changed.Updated
		updated.Kept = append(updated.Kept, changed.Kept...)
		events = append(events, announced...)
	}
	appended := make([]model.Event, 0, len(events))
	if len(events) > 0 {
		if err := s.Deps.Events.LockOwners(ctx, tx, events...); err != nil {
			return markUpdatesV2{}, nil, fmt.Errorf("lock the changed marks' projects: %w", err)
		}
		for _, event := range events {
			written, err := s.AppendEvent(ctx, tx, event)
			if err != nil {
				return markUpdatesV2{}, nil, err
			}
			appended = append(appended, written)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return markUpdatesV2{}, nil, err
	}
	if asked {
		accesslog.NoteInboxDismissed(ctx, dismissed)
	}
	return updated, appended, nil
}

func lockMarkThreads(
	ctx context.Context, tx pgx.Tx, actor model.Actor, login string, threads, roots []string, answers []asks.NamedAnswer, credential []byte,
	owners func(context.Context, pgx.Tx, ...store.Owner) error,
) (markHeld, []string, error) {
	read := newInboxReadThreads()
	if len(threads) > 0 {
		if err := readInboxReplyRows(ctx, tx, &read, inboxDismissNamedThreads, login, threads); err != nil {
			return nil, nil, err
		}
	}
	if len(roots) > 0 {
		if err := readInboxAgentRows(ctx, tx, &read, inboxDismissAgentByID, append(core.UnreadDirectRepliesArgs(actor.ID, nil), roots, credential)); err != nil {
			return nil, nil, err
		}
	}
	for _, answer := range answers {
		if answer.IssueKey != nil {
			read.issues = append(read.issues, *answer.IssueKey)
		} else if answer.ArtifactID != nil {
			read.documents = append(read.documents, *answer.ArtifactID)
		}
	}
	if err := lockInboxReadOwners(ctx, tx, read, owners); err != nil {
		return nil, nil, err
	}
	if len(read.agentRoots) > 0 {
		if err := lockInboxAgentRoots(ctx, tx, read.agentRoots); err != nil {
			return nil, nil, err
		}
	}
	var held markHeld
	if len(read.threads) > 0 {
		if err := lockInboxThreads(ctx, tx, login, read.threads); err != nil {
			return nil, nil, err
		}
		held = make(markHeld, len(read.threads))
		for _, thread := range read.threads {
			held[thread] = struct{}{}
		}
	}
	return held, read.agentRoots, nil
}

var markProjects = `
	select project_key from (
		select project_key from issues where key = any($1::text[])
		union
		select a.project_key from ` + askrows.Unchecked(askrows.ID, askrows.ProjectKey) + ` a
		where a.id = any($2::uuid[])
		union
		select project_key from user_threads where login = $3 and thread_id = any($4::uuid[])
	) named
	where project_key is not null`

func lockMarkProjects(ctx context.Context, tx pgx.Tx, login string, issues, asks, threads []string) error {
	if len(issues) == 0 && len(asks) == 0 && len(threads) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, markProjects, issues, asks, login, threads)
	if err != nil {
		return fmt.Errorf("read the marks' projects: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the marks' projects: %w", err)
	}
	projects := make([]store.Owner, 0, len(keys))
	for _, key := range keys {
		projects = append(projects, store.ProjectOwner(key))
	}
	if err := store.LockOwners(ctx, tx, projects...); err != nil {
		return fmt.Errorf("lock the marks' projects: %w", err)
	}
	return nil
}

func (s *Server) planMarkWrite(w http.ResponseWriter, r *http.Request, actor model.Actor, write markWrite, dismissals *markDismissals) (markStep, bool) {
	switch input := write.arm.(type) {
	case issueMarkV2Input:
		dismissals.issues = append(dismissals.issues, write.id)
		acting, ok := s.ActSessionFromBody(w, r, actor, input.Actor)
		if !ok {
			return nil, false
		}
		if err := lastReadSeqRefusal(input.LastReadSeq); err != nil {
			s.WriteHandlerError(w, r, err)
			return nil, false
		}
		if input.PinnedItems != nil {
			if err := pinnedItemsRefusal(*input.PinnedItems); err != nil {
				s.WriteHandlerError(w, r, err)
				return nil, false
			}
			for _, item := range *input.PinnedItems {
				apiform.WarnLoneCR(r.Context(), "pinned_items.id", item.ID)
			}
		}
		state := userIssueStateInput{Pinned: input.Pinned, LastReadSeq: input.LastReadSeq, Seq: input.Seq}
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markUpdatesV2, []model.Event, error) {
			_, event, err := s.writeUserIssueStateIn(ctx, tx, acting, write.id, state, input.PinnedItems)
			var stale *userStateStale
			if errors.As(err, &stale) {
				return markUpdatesV2{}, nil, &markStale{mark: IssueMark(write.id, stale.state)}
			}
			if err != nil {
				return markUpdatesV2{}, nil, err
			}
			return markUpdatesV2{Updated: 1}, []model.Event{event}, nil
		}, true
	case agentMarkV2Input:
		parsed, err := parseUserAgentStateInput(s.Clock().Now(), write.id, userAgentStateInput(input))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return nil, false
		}
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markUpdatesV2, []model.Event, error) {
			announced, err := s.writeUserAgentStateIn(ctx, tx, actor, write.id, parsed)
			if err != nil || !announced {
				return markUpdatesV2{}, nil, err
			}
			return markUpdatesV2{Updated: 1}, []model.Event{userAgentStateEvent(actor, write.id)}, nil
		}, true
	case artifactMarkV2Input:
		if input.ReadVersion == nil || *input.ReadVersion < 0 || !core.FitsIntegerColumn(*input.ReadVersion) {
			core.WriteError(w, r, apicode.InvalidState, fmt.Sprintf("read_version must be a whole number from 0 to %d", core.MaxIntegerColumn))
			return nil, false
		}
		return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markUpdatesV2, []model.Event, error) {
			_, err := writeDocumentRead(ctx, tx, model.CanonicalLogin(actor.ID), write.id, *input.ReadVersion)
			return markUpdatesV2{Updated: 1}, nil, err
		}, true
	case threadMarkV2Input:
		return s.planThreadMark(w, r, actor, write.id, input, dismissals)
	case messageMarkV2Input:
		return planMessageMark(w, r, write.id, input, dismissals)
	case AskMarkV2Input:
		dismissals.asks = append(dismissals.asks, write.id)
		return s.planAskMark(w, r, actor, write.id, input)
	case answerMarkV2Input:
		return s.planAnswerMark(w, r, actor, write, input, dismissals)
	}
	s.WriteHandlerError(w, r, fmt.Errorf("a %s mark's write was read as %T, which no kind's arm is", write.kind, write.arm))
	return nil, false
}

func (s *Server) planThreadMark(w http.ResponseWriter, r *http.Request, actor model.Actor, id string, input threadMarkV2Input, dismissals *markDismissals) (markStep, bool) {
	if input.ReadThrough == nil && input.Dismissed == nil {
		core.WriteError(w, r, apicode.InvalidState, "read_through or dismissed is required")
		return nil, false
	}
	if input.ReadThrough != nil {
		if _, err := parseAgentStateCutoff(s.Clock().Now(), "read_through", input.ReadThrough); err != nil {
			s.WriteHandlerError(w, r, err)
			return nil, false
		}
	}
	switch {
	case input.Dismissed == nil:
	case !*input.Dismissed:
		dismissals.restore.threads = append(dismissals.restore.threads, id)
	case input.Version == nil || *input.Version < 0:
		code := apicode.InvalidState
		if input.Version == nil {
			code = apicode.PreconditionRequired
		}
		core.WriteError(w, r, code, "a dismissal of a thread requires version, the thread's version as GET "+
			"/api/v2/me/threads answered it, a non-negative integer: it is written only while the thread still holds it")
		return nil, false
	default:
		dismissals.dismiss.threads = append(dismissals.dismiss.threads, id)
		dismissals.dismiss.seenVersions[id] = *input.Version
	}
	if input.ReadThrough == nil {
		return nil, true
	}
	dismissals.read = append(dismissals.read, id)
	return func(ctx context.Context, tx pgx.Tx, held markHeld) (markUpdatesV2, []model.Event, error) {
		if _, taken := held[id]; !taken {
			return markUpdatesV2{}, nil, nil
		}
		event, err := s.moveThreadReadIn(ctx, tx, actor, id, *input.ReadThrough)
		changed, events := markEvents(event)
		return changed, events, err
	}, true
}

func planMessageMark(w http.ResponseWriter, r *http.Request, id string, input messageMarkV2Input, dismissals *markDismissals) (markStep, bool) {
	const requires = "a dismissal of a direct conversation requires newest_reply and unread_replies, each a message id: " +
		"the newest session reply the page drew in the thread and the replies it drew as unread"
	switch {
	case input.Dismissed == nil:
		core.WriteError(w, r, apicode.InvalidState, "dismissed is required")
		return nil, false
	case !*input.Dismissed:
		dismissals.restore.roots = append(dismissals.restore.roots, id)
		return nil, true
	}
	var missing []string
	if input.NewestReply == nil {
		missing = append(missing, "newest_reply")
	}
	if input.UnreadReplies == nil {
		missing = append(missing, "unread_replies")
	}
	if len(missing) > 0 {
		core.WriteError(w, r, apicode.PreconditionRequired, requires+"; missing "+strings.Join(missing, " and "))
		return nil, false
	}
	newest, err := uuid.Parse(*input.NewestReply)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidState, requires)
		return nil, false
	}
	unread := make([]string, 0, len(*input.UnreadReplies))
	for _, reply := range *input.UnreadReplies {
		parsed, err := uuid.Parse(reply)
		if err != nil {
			core.WriteError(w, r, apicode.InvalidState, requires)
			return nil, false
		}
		unread = append(unread, parsed.String())
	}
	dismissals.dismiss.roots = append(dismissals.dismiss.roots, id)
	dismissals.dismiss.seenNewest[id] = newest.String()
	dismissals.dismiss.seenUnread = append(dismissals.dismiss.seenUnread, unread...)
	return nil, true
}

func (s *Server) planAskMark(w http.ResponseWriter, r *http.Request, actor model.Actor, id string, input AskMarkV2Input) (markStep, bool) {
	until, provided, err := apiform.TriState(input.SnoozedUntil, nil, func(raw json.RawMessage) (*time.Time, error) {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, err
		}
		at, err := time.Parse(time.RFC3339, text)
		return &at, err
	})
	if !provided {
		core.WriteError(w, r, apicode.SnoozeInput, "snoozed_until is required: the time to snooze the ask until, or null to un-snooze it")
		return nil, false
	}
	if err != nil {
		core.WriteError(w, r, apicode.SnoozeInput, "snoozed_until must be an RFC3339 timestamp, or null to un-snooze the ask")
		return nil, false
	}
	return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markUpdatesV2, []model.Event, error) {
		event, err := conversationkit.Of(s.Server).AskUses().SnoozeIn(ctx, tx, id, until, actor)
		changed, events := markEvents(event)
		return changed, events, err
	}, true
}

func (s *Server) planAnswerMark(w http.ResponseWriter, r *http.Request, actor model.Actor, write markWrite, input answerMarkV2Input, dismissals *markDismissals) (markStep, bool) {
	if input.Agreed == nil {
		core.WriteError(w, r, apicode.InvalidState, "agreed is required: true marks the answer, and false takes the mark off")
		return nil, false
	}
	dismissals.answers = append(dismissals.answers, write.answer)
	return func(ctx context.Context, tx pgx.Tx, _ markHeld) (markUpdatesV2, []model.Event, error) {
		agreement, err := conversationkit.Of(s.Server).AskUses().AgreeIn(ctx, tx, write.answer, *input.Agreed, actor)
		switch {
		case errors.Is(err, asks.ErrNone):
			return markUpdatesV2{}, nil, missingAnswer(write.sent)
		case err != nil:
			return markUpdatesV2{}, nil, err
		case agreement.Changed:
			return markUpdatesV2{Updated: 1}, nil, nil
		case agreement.Kept:
			return markUpdatesV2{Kept: []keptAgreementV2{{Kind: write.kind, ID: write.id}}}, nil, nil
		}
		return markUpdatesV2{}, nil, nil
	}, true
}

const restoreThroughAll = "infinity"

func parseMarksScope(types []string, filters inboxThreadFilters) (inboxReadScope, error) {
	switch {
	case len(types) == 0:
		return parseInboxReadScope(filters)
	case len(filters.Kind) > 0:
		return inboxReadScope{}, core.Errorf(apicode.InvalidQuery, "narrow the threads by type or by filter.kind, not by both")
	default:
		return parseInboxTypedScope(inboxTypedThreadFilters{Type: types, inboxScopeFilters: filters.inboxScopeFilters})
	}
}

func (s *Server) patchMarksByFilter(w http.ResponseWriter, r *http.Request, actor model.Actor, types []string, filter *inboxThreadFilters, set markSetV2) (int, bool) {
	var filters inboxThreadFilters
	if filter != nil {
		filters = *filter
	}
	scope, err := parseMarksScope(types, filters)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return 0, false
	}
	checked := func(name string, mark *string) bool {
		if _, err := parseAgentStateCutoff(s.Clock().Now(), name, mark); err != nil {
			s.WriteHandlerError(w, r, err)
			return false
		}
		return true
	}
	var changed int
	var events []model.Event
	switch {
	case set.ReadThrough != nil && set.DismissedThrough == nil && set.Dismissed == nil:
		if !checked("read_through", set.ReadThrough) {
			return 0, false
		}
		changed, events, err = s.markInboxReadThreads(r, actor, *set.ReadThrough, scope)
	case set.ReadThrough == nil && set.DismissedThrough != nil && (set.Dismissed == nil || *set.Dismissed):
		if !checked("dismissed_through", set.DismissedThrough) {
			return 0, false
		}
		changed, events, err = s.dismissInboxThreads(r, actor,
			inboxDismissPlanOf(inboxDismissRequest{DismissThrough: set.DismissedThrough}), inboxDismissRows{}, scope)
	case set.ReadThrough == nil && set.Dismissed != nil && !*set.Dismissed:
		through := restoreThroughAll
		if set.DismissedThrough != nil {
			if !checked("dismissed_through", set.DismissedThrough) {
				return 0, false
			}
			through = *set.DismissedThrough
		}
		changed, events, err = s.dismissInboxThreads(r, actor,
			inboxDismissPlanOf(inboxDismissRequest{DismissThrough: &through, Restore: true}), inboxDismissRows{}, scope)
	default:
		core.WriteError(w, r, apicode.InvalidState, "set takes read_through, dismissed_through, or dismissed false "+
			"(with dismissed_through to bound the restore), one of the three")
		return 0, false
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return 0, false
	}
	s.Publish(r.Context(), events...)
	return changed, true
}

type MarkV2 struct {
	Kind          string                  `json:"kind" enum:"issue,agent,artifact,thread,message,ask,answer"`
	ID            string                  `json:"id"`
	Pinned        *bool                   `json:"pinned,omitempty"`
	LastReadSeq   *int                    `json:"last_read_seq,omitempty"`
	PinnedItems   *[]pinnedItemV2         `json:"pinned_items,omitempty"`
	Seq           *int64                  `json:"seq,omitempty"`
	ClearedBefore *string                 `json:"cleared_before,omitempty"`
	UnreadReplies *int                    `json:"unread_replies,omitempty"`
	PinnedAt      *string                 `json:"pinned_at,omitempty"`
	ReadThrough   *string                 `json:"read_through,omitempty"`
	ReadVersion   *int                    `json:"read_version,omitempty"`
	ReadAt        *string                 `json:"read_at,omitempty"`
	Dismissed     *bool                   `json:"dismissed,omitempty"`
	DismissedAt   *string                 `json:"dismissed_at,omitempty"`
	Version       *int64                  `json:"version,omitempty"`
	SnoozedUntil  *string                 `json:"snoozed_until,omitempty"`
	Agreed        *bool                   `json:"agreed,omitempty"`
	AgreedAt      *string                 `json:"agreed_at,omitempty"`
	AnswerAt      *string                 `json:"answer_at,omitempty"`
	AskID         *string                 `json:"ask_id,omitempty"`
	Current       *bool                   `json:"current,omitempty"`
	ThroughToken  *model.MyAgreementToken `json:"through_token,omitempty"`
}

func IssueMark(key string, state model.UserIssueState) MarkV2 {
	return MarkV2{
		Kind: "issue", ID: key, Pinned: new(state.Pinned), LastReadSeq: new(state.LastReadSeq),
		PinnedItems: new(pinnedItemsOf(state.Dismissed)), Seq: new(state.Seq),
	}
}

func agentMark(session string, state UserAgentState) MarkV2 {
	return MarkV2{
		Kind: "agent", ID: session, ClearedBefore: state.ClearedBefore, ReadThrough: state.ReadThrough,
		UnreadReplies: new(state.UnreadReplies), Pinned: new(state.PinnedAt != nil), PinnedAt: state.PinnedAt,
	}
}

func answerMark(event int64, askID string, answerAt time.Time) MarkV2 {
	return MarkV2{
		Kind: "answer", ID: strconv.FormatInt(event, 10), Agreed: new(false),
		AnswerAt: new(apiform.Timestamp(answerAt)), AskID: &askID,
	}
}

func unagreedMark(answer asks.NamedAnswer) MarkV2 {
	return answerMark(answer.Event, answer.AskID, answer.At)
}

func defaultMark(kind, id string) MarkV2 {
	switch kind {
	case "issue":
		return IssueMark(id, model.UserIssueState{})
	case "agent":
		return agentMark(id, UserAgentState{})
	case "thread", "message":
		return MarkV2{Kind: kind, ID: id, Dismissed: new(false)}
	}
	return MarkV2{Kind: kind, ID: id}
}

type storedMarks struct{ rows, seen, order string }

type pagedMarks struct {
	id, idType, columns, from string
	seen                      func(viewer string) string
}

var pagedMarksOf = map[string]pagedMarks{
	"issue": {
		id: "issue_key", idType: "text", columns: "pinned, last_read_seq, dismissed, seq",
		from: `from user_issue_state where login = $1`,
		seen: func(viewer string) string { return access.ProjectClause(access.KeyProjectSQL("issue_key"), viewer) },
	},
	"artifact": {
		id: "r.artifact_id", idType: "uuid", columns: "version, read_at",
		from: `from user_document_reads r where r.login = $1
		  and not exists (select 1 from artifact_deletions d where d.artifact_id = r.artifact_id and d.deleted_at is not null)`,
		seen: func(viewer string) string {
			return `exists (select 1 from artifacts marked where marked.id = r.artifact_id and ` + access.DocumentClause("marked", viewer) + ` offset 0)`
		},
	},
	"thread": {
		id: "thread_id", idType: "uuid", columns: "read_through, dismissed_at, version",
		from: `from user_threads where login = $1`,
		seen: func(viewer string) string { return access.ProjectClause("project_key", viewer) },
	},
	"ask": {
		id: "s.ask_id", idType: "uuid", columns: "snoozed_until",
		from: `from ` + askrows.SnoozedUnchecked + ` s where s.login = $1`,
		seen: func(viewer string) string {
			return `exists (select 1 from ` + askrows.Seen(viewer, askrows.ID) + ` marked where marked.id = s.ask_id offset 0)`
		},
	},
}

func (marks pagedMarks) pageOf(list, id string) string {
	return `
	select counted.total, page.id::text, ` + marks.columns + `
	from (select count(*)::int as total ` + list + `) counted
	left join (select ` + id + ` as id ` + list + ` order by ` + id + ` limit $2 offset $3) page on true
	left join lateral (select ` + marks.columns + ` ` + marks.from + ` and ` + marks.id + ` = page.id offset 0) mark on true
	order by page.id`
}

func (marks pagedMarks) pageOfSeen(list string) string {
	return `
	with seen as materialized (select ` + marks.id + ` as id ` + list + `)` + marks.pageOf(`from seen`, `id`)
}

type totalledRow struct {
	pgx.CollectableRow
	total *int
}

func (row totalledRow) Scan(columns ...any) error {
	return row.CollectableRow.Scan(append([]any{row.total}, columns...)...)
}

func cutMarks(marks []MarkV2, limit, offset int) []MarkV2 {
	start := min(offset, len(marks))
	return marks[start:min(start+limit, len(marks))]
}

// MarksPage answers the marks of kind that actor holds, in the order of their ids and the answers by the newest agreement: at
// most limit of them from offset on, and how many the list holds in all. It holds every mark where ids is nil, else the marks
// on ids, and where has names a state only the marks that hold one of its states, which the kind must be able to hold.
// For a kind of pagedMarksOf the total and the offset pass over ids alone, and the row of a mark is read for the page
// alone. The access rule is asked once for each mark: asked in the count and again for the page, it would double the
// cost of a deep page.
func (s *Server) MarksPage(ctx context.Context, actor model.Actor, kind string, ids, has []string, limit, offset int) ([]MarkV2, int, error) {
	if kind == "answer" {
		return s.answerMarksPage(ctx, actor, ids, limit, offset)
	}
	stored, paged := pagedMarksOf[kind]
	if !paged {
		marks, err := s.marksOf(ctx, actor, kind, ids)
		if len(has) > 0 {
			marks = slices.DeleteFunc(marks, func(mark MarkV2) bool { return !mark.holdsAny(has) })
		}
		return cutMarks(marks, limit, offset), len(marks), err
	}
	login := model.CanonicalLogin(actor.ID)
	if kind == "issue" {
		login = actor.ID
	}
	args, list := []any{login, limit, offset}, stored.from
	if ids != nil {
		args = append(args, slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
			return stored.idType == "uuid" && uuid.Validate(id) != nil
		}))
		list += ` and ` + stored.id + ` = any($4::` + stored.idType + `[])`
	}
	if slices.Contains(has, "pinned") {
		list += ` and pinned`
	}
	seen := list + ` and ` + stored.seen(fmt.Sprintf("$%d", len(args)+1))
	statement, args := core.HeldStatement(ctx, stored.pageOf(list, stored.id), stored.pageOfSeen(seen), args...)
	rows, err := s.Deps.Store.Pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("read a page of the %s marks: %w", kind, err)
	}
	total := 0
	marks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (MarkV2, error) {
		if values := row.RawValues(); values[1] == nil {
			return MarkV2{}, row.Scan(append([]any{&total}, make([]any, len(values)-1)...)...)
		}
		return scanMark(kind, totalledRow{row, &total})
	})
	if err != nil {
		return nil, 0, fmt.Errorf("read a page of the %s marks: %w", kind, err)
	}
	return slices.DeleteFunc(marks, func(mark MarkV2) bool { return mark.Kind == "" }), total, nil
}

var storedMarksOf = map[string]storedMarks{
	"message": {
		rows: `select r.message_id::text, r.dismissed_at from user_agent_thread_dismissed r
		where r.login = $1 and ($2::uuid[] is null or r.message_id = any($2))`,
		seen:  `exists (select 1 from messages marked where marked.id = r.message_id and ` + access.ConversationClause("marked", "$3") + ` offset 0)`,
		order: ` order by r.message_id`,
	},
}

func (s *Server) marksOf(ctx context.Context, actor model.Actor, kind string, ids []string) ([]MarkV2, error) {
	if kind == "agent" {
		var only *string
		if len(ids) == 1 {
			only = &ids[0]
		}
		states, err := s.LoadUserAgentStates(ctx, actor.ID, only)
		if err != nil {
			return nil, err
		}
		named := make(map[string]bool, len(ids))
		for _, id := range ids {
			named[id] = true
		}
		marks := make([]MarkV2, 0, len(states))
		for _, session := range slices.Sorted(maps.Keys(states)) {
			if ids == nil || named[session] {
				marks = append(marks, agentMark(session, states[session]))
			}
		}
		return marks, nil
	}
	stored, ok := storedMarksOf[kind]
	if !ok {
		return nil, fmt.Errorf("no mark has the kind %q", kind)
	}
	ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return uuid.Validate(id) != nil })
	statement, args := core.HeldStatement(ctx, stored.rows+stored.order, stored.rows+" and "+stored.seen+stored.order,
		model.CanonicalLogin(actor.ID), ids)
	rows, err := s.Deps.Store.Pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read the %s marks: %w", kind, err)
	}
	marks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (MarkV2, error) { return scanMark(kind, row) })
	if err != nil {
		return nil, fmt.Errorf("read the %s marks: %w", kind, err)
	}
	return marks, nil
}

func (s *Server) answerMarksPage(ctx context.Context, actor model.Actor, ids []string, limit, offset int) ([]MarkV2, int, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, 0, err
	}
	var events []int64
	if ids != nil {
		events = answerEventIDs(ids)
	}
	defer core.AuthTimeOf(ctx).Span()()
	agreed, total, err := s.AskReads().AgreedAnswers(ctx, model.CanonicalLogin(actor.ID), viewer, events, asks.Page{Limit: limit, Offset: offset})
	if err != nil {
		return nil, 0, err
	}
	marks := make([]MarkV2, len(agreed))
	for index, one := range agreed {
		marks[index] = answerMark(one.Event, one.AskID, one.AnswerAt)
		marks[index].Agreed, marks[index].AgreedAt = new(true), new(apiform.Timestamp(one.At))
		marks[index].Current, marks[index].ThroughToken = &one.Current, one.Token
	}
	return marks, total, nil
}

func answerEventID(id string) (int64, bool) {
	event, err := strconv.ParseInt(id, 10, 64)
	return event, err == nil && event > 0 && strconv.FormatInt(event, 10) == id
}

func answerEventIDs(ids []string) []int64 {
	events := []int64{}
	for _, id := range ids {
		if event, named := answerEventID(id); named {
			events = append(events, event)
		}
	}
	return events
}

func scanMark(kind string, row pgx.CollectableRow) (MarkV2, error) {
	mark := MarkV2{Kind: kind}
	switch kind {
	case "issue":
		var state model.UserIssueState
		var pinnedItems []byte
		if err := row.Scan(&mark.ID, &state.Pinned, &state.LastReadSeq, &pinnedItems, &state.Seq); err != nil {
			return MarkV2{}, err
		}
		if err := json.Unmarshal(pinnedItems, &state.Dismissed); err != nil {
			return MarkV2{}, err
		}
		return IssueMark(mark.ID, state), nil
	case "artifact":
		var version int
		var at time.Time
		if err := row.Scan(&mark.ID, &version, &at); err != nil {
			return MarkV2{}, err
		}
		mark.ReadVersion, mark.ReadAt = &version, new(apiform.Timestamp(at))
	case "thread":
		var readThrough time.Time
		var dismissedAt *time.Time
		var version int64
		if err := row.Scan(&mark.ID, &readThrough, &dismissedAt, &version); err != nil {
			return MarkV2{}, err
		}
		mark.ReadThrough, mark.Dismissed, mark.DismissedAt = new(apiform.Timestamp(readThrough)), new(dismissedAt != nil), apiform.TimestampPtr(dismissedAt)
		mark.Version = &version
	case "message":
		var dismissedAt time.Time
		if err := row.Scan(&mark.ID, &dismissedAt); err != nil {
			return MarkV2{}, err
		}
		mark.Dismissed, mark.DismissedAt = new(true), new(apiform.Timestamp(dismissedAt))
	case "ask":
		var snoozedUntil time.Time
		if err := row.Scan(&mark.ID, &snoozedUntil); err != nil {
			return MarkV2{}, err
		}
		mark.SnoozedUntil = new(apiform.Timestamp(snoozedUntil))
	}
	return mark, nil
}

func (s *Server) MarkOf(ctx context.Context, actor model.Actor, kind, id string) (MarkV2, error) {
	marks, _, err := s.MarksPage(ctx, actor, kind, []string{id}, nil, 1, 0)
	switch {
	case err != nil:
		return MarkV2{}, err
	case len(marks) == 0:
		return defaultMark(kind, id), nil
	}
	return marks[0], nil
}
