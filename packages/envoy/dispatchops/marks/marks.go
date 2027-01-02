// Package marks declares the list of a person's marks and the write of several of them: the person's own state on
// issues, agent sessions, artifacts, threads, messages, asks and answers.
package marks

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Operations is the module's set.
var Operations = routing.NewSet("marks", routing.Policy{Resource: "marks", Key: "{kind}/{id}"})

// List is the caller's stored marks, or the marks on the targets that the query names.
var List = routing.Declare(Operations, routing.Operation[ListInput, ListOutput]{
	Huma: huma.Operation{
		Method: http.MethodGet, Path: "/me/marks",
		Description: "The caller's stored marks, of the kind kind= names (issue, agent, artifact, thread, message, ask " +
			"or answer; every kind where it names none), by kind in that order and then by id, the answers by the newest " +
			"agreement. kind= with ids=<id>,<id>... answers one row for each target that ids= names, in that order: its stored " +
			"mark, or its default state where the caller has written none, so one request reads the state of every row a page " +
			"draws. A target that is missing, one that the caller cannot read and an id of the wrong form are left out of the items and of " +
			"total, also where ids= names nothing else; " +
			"the person's own sign-in gets a row for every agent session it names, known or not. ids= without kind= answers the " +
			"stored marks on those ids alone. has=pinned,unread_replies, or one of the two, keeps the marks " +
			"that are pinned or hold an unread reply, any value named being enough, and total counts those alone: a page " +
			"that starts reads the sessions of its sidebar with kind=agent&has=pinned,unread_replies. " + Text +
			"; " + AnswerText + ". An agent mark is listed for the sessions " +
			"the caller has cleared, read, pinned or holds an unread reply from; a thread mark for the threads the " +
			"caller wrote in or was mentioned in; a mark of any other kind once the caller has written it. It leaves out " +
			"a mark on a thread, issue, artifact, message or ask that the caller can no longer read, and one on an answer of such an ask. Needs the person scope. limit 1 " +
			"to 200 (default 50) and offset; {items, total, " +
			"limit, offset}.",
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2, Sight: routing.SightOpenOnly, Kind: routing.KindCollection,
		Read:       routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		OwnerRules: []ownerrule.Rule{store.OwnerReadsOwnAgreementTokenNames},
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit},
			{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset},
		},
	},
})

// Write writes the marks that the body's items name, or those of the threads that its filter takes.
var Write = routing.Declare(Operations, routing.Operation[WriteInput, WriteOutput]{
	Huma: huma.Operation{
		Method: http.MethodPatch, Path: "/me/marks",
		Description: "Write several of the caller's marks at once, answering updated, how many marks it wrote: an " +
			"issue item counts 1 and appends user_state.updated even where it moves no field. The body is either items, a named set, each " +
			"item {kind, id, ...fields} of one mark written as PATCH /api/v2/me/marks/{kind}/{id} writes it, or of an answer, every " +
			"target held to exist before anything is written, and " +
			"every item written in one transaction, so a refusal of any item writes none of them; or " +
			"the Inbox's own narrowing of its threads - filter {kind (reply, agent; both by default), priority (P0, P1, P2, P3, none, each matched " +
			"against the priority the thread's issue resolves to: its own, else that of the nearest issue above it " +
			"that has one, as the row's resolved_priority says), urgency (low, med, high, blocking, none), project (a " +
			"key, none), issue or artifact}, each " +
			"absent list meaning every value - with set read_through, marking read the unread threads it narrows " +
			"to whose newest reply is at or before read_through, an agent reply marked read by id; dismissed_through, " +
			"taking out of the Inbox the threads it narrows to whose newest reply is at or before it; or {dismissed: " +
			"false, dismissed_through?}, putting back the dismissed threads it narrows to, dismissed at or before " +
			"dismissed_through where it is given. Each time is RFC3339 and no more than a minute ahead of the server. " +
			"type in the query, beside a set and in place of filter.kind, takes one or more, separated by commas, of the " +
			"types the Inbox's Type filter draws a thread row as: question, decision and approval for the thread of an " +
			"ask of that type (the row's ask_type, as GET /api/v2/me/threads answers it), comment for a comment thread " +
			"with no check-in, check-in for a comment thread with a check-in that is not removed, " +
			"message for an issue message thread and agent for an Agent row, so type=comment,message takes no ask's " +
			"thread and no thread with a check-in. The rest of the filter narrows beside it. A server that does not know the key refuses it 400 " +
			"QUERY_KEY_UNKNOWN, where it would leave out an unknown member of the body and take the threads of every type. " +
			"An empty type or one outside those seven is 400 INVALID_QUERY. Both forms at once, neither, an items that is empty or null, a malformed filter, a set of " +
			"none of its forms or of two, type beside items or beside filter.kind, an item of an unknown kind, with id left out or empty " +
			"or with a field of the wrong JSON type, and items naming one mark twice are 400 INVALID_INPUT. An item that is no object, or whose " +
			"kind or id is no string, is 400 INVALID_JSON. The refusal of an item whose target is missing or deleted names the target by its kind and by the id " +
			"as the item sent it, and says no more of it, also where it is 410 ARTIFACT_DELETED. " +
			WriteText + " " + AnswerWriteText +
			"Needs the person scope, which a project-scoped session's token does not hold. A " +
			"credential that proved a session, a token the secrets broker issued, writes through items the agent " +
			"marks of that session alone: an agent item of another session is 403 SESSION_SCOPE, and no item is " +
			"written. The filter form names no session, so with kind agent or type=agent it marks the agent replies of " +
			"each session whose conversation the caller may read.",
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2, Sight: routing.SightOpenOnly, Kind: routing.KindCollection,
		Scope: routing.ScopeSession, KeptAnswer: routing.KeptMarks,
		Refusals: append(WriteRefusals(),
			apicode.Refusal{Condition: apicode.AnswerMissing, Code: apicode.AnswerNotFound},
			apicode.Refusal{Condition: apicode.AnswerMoved, Code: apicode.AskAnswerChanged}),
	},
	Answers: routing.AnswerForm{Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: MarkStaleV2{}}}},
})

// TargetRefusals are the refusals of a mark whose target is not there.
func TargetRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
		{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
		{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound},
		{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted},
		{Condition: apicode.ThreadMissing, Code: apicode.ThreadNotFound},
		{Condition: apicode.MessageMissing, Code: apicode.MessageNotFound},
		{Condition: apicode.AskMissing, Code: apicode.AskNotFound},
	}
}

// WriteRefusals are those of TargetRefusals and of a write of a mark.
func WriteRefusals() []apicode.Refusal {
	return append(TargetRefusals(),
		apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
		apicode.Refusal{Condition: apicode.MarkStateInvalid, Code: apicode.InvalidState},
		apicode.Refusal{Condition: apicode.SnoozeInvalid, Code: apicode.SnoozeInput},
		apicode.Refusal{Condition: apicode.RevisionMoved, Code: apicode.PreconditionFailed},
		apicode.Refusal{Condition: apicode.RevisionMissing, Code: apicode.PreconditionRequired},
		apicode.Refusal{Condition: apicode.MarkSessionUnread, Code: apicode.SessionScope},
	)
}

type ListInput struct {
	routing.Chain
	Limit  int                      `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Offset int                      `query:"offset" minimum:"0" default:"0"`
	Kind   routing.Optional[string] `query:"kind" enum:"issue,agent,artifact,thread,message,ask,answer"`
	IDs    []string                 `query:"ids"`
	Has    []string                 `query:"has" enum:"pinned,unread_replies"`
}

// Query is the page that the list answers.
func (in ListInput) Query() routing.PageQuery {
	return routing.PageQuery{Limit: in.Limit, Offset: in.Offset}
}

type ListOutput struct{ Body dispatchwire.Page[MarkV2] }

type WriteInput struct {
	routing.Chain
	Type []string `query:"type" enum:"question,decision,approval,comment,check-in,message,agent"`
	Body MarksPatchV2Input
}

type WriteOutput struct{ Body MarkUpdatesV2 }
