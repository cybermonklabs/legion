package issues

import (
	"context"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/node-operations", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Write the issue's requirement and check nodes, the spec its conversation produces, and supersede branches of it: {actor?, ops}, " +
			"1 to 100 ops applied in order in one transaction, so a refused op writes nothing. An op is " +
			"create {kind: requirement|check, text, under, after, serves, informed_by, fields}, text {node, text}, " +
			"set {node, any of fields, serves and informed_by}, " +
			"move {node, under, after}, settle, unsettle, delete or restore {node}, and change_kind {node, kind, the new kind's members}. under is the node's source on this issue: an ask a " +
			"person answered, a person's comment or message, on a document's text or not, an agent's comment or message a person " +
			"replied to, a constraint every reader of the issue sees, or for a check a requirement it serves; a check with no " +
			"under stands under the first requirement it serves. Any other source is 400 NODE_NEEDS_SOURCE. after names the node right " +
			"above the node's place among the nodes that stand right under under, or under itself for the first place; the node keeps " +
			"that place whatever is written later. A rejected or withdrawn node stays on the page, so after may name it. A create " +
			"without after stands after every node under under made before it, and after each node an earlier op of the same write " +
			"placed under under, so creates keep the order of their ops; a move without after stands after every node under " +
			"under; a move to the parent the node already has, without after, changes nothing. An after that names no such node is " +
			"400 UNDER_INPUT. In serves and under of a create, op:N names the node that op N of the same write made, N counting " +
			"from 1, so one write proposes a requirement and the check that serves it. fields are a " +
			"check's, every attribute of the check block but serves, each a string; an empty value clears one in set, and a " +
			"before_merge check, the default when, needs negative_control (400 NEGATIVE_CONTROL_REQUIRED). informed_by is a " +
			"requirement's alone: the asks, comments, messages and constraints of this issue that informed it beside its " +
			"source, each one the writer reads, else 400 INFORMED_BY_UNREADABLE; set replaces the whole list, [] clears it, " +
			"and the source rule of under does not apply to it. A credential that " +
			"holds approve, which a signed-in browser's does, writes a node settled and settles, unsettles, deletes and " +
			"restores any node; another writes proposed, its edit of a settled node makes it proposed again but for a change " +
			"of informed_by alone, it deletes " +
			"only a node it wrote itself that was never settled, and it restores only such a node whose delete it wrote: " +
			"itself is the same author, kind and id acting through one session its credential proved both times, or, " +
			"with no proved session, through one token, or, with neither, one person at the browser both times, so two " +
			"sessions of one person are two writers, an act at the browser is no token's, and the shared bearer is nobody; " +
			"else 403 SETTLE_NOT_PERMITTED or DELETE_NOT_PERMITTED. An edit of a settled node by a credential that holds " +
			"approve keeps it settled and names that writer as the one who settled it. delete and " +
			"restore act on the node alone, and restore brings back the state the node held before its delete. These four " +
			"read no text, under, after, serves, informed_by or fields, and a write that names one of those with them is 400 NODE_OPERATION_INPUT. A restore " +
			"brings a node back only under a source a create could name, or for a check under a requirement it serves, " +
			"else 400 NODE_NEEDS_SOURCE: one whose source went while it was gone stays gone. Every op but " +
			"create takes an optional revision of the node, and a revision that is not current is 409 NODE_CHANGED with the " +
			"node and its current_revision. One exception: a text or set by a credential without approve that names no " +
			"revision, where no earlier op of the write named that node's, is 409 NODE_CHANGED the same way when it would " +
			"replace the text, a field or the serves a person last wrote with approve: read the node and send its revision. " +
			"A move under the node itself, or under any node that stands beneath it, ask and comment included, is 409 " +
			"NODE_UNDER_ITSELF. A move also takes as node an ask or a root comment of the issue that every reader of the issue " +
			"sees, dispatch://{key}/ask/<uuid> or dispatch://{key}/comment/<uuid>, and gives it a new place in the tree; no other " +
			"op but change_kind takes one (400 NODE_OPERATION_INPUT). Its under is the issue itself, dispatch://{key}, for the top of the tree, or " +
			"a requirement or a check of the issue, or an ask or a comment of the issue, and for an ask a message of it too, each " +
			"one that every reader sees, and no deleted comment or message; any other under is 400 UNDER_INPUT, a comment under " +
			"a message included. A comment written under an ask or a comment is a reply to it; a comment moved under one is only " +
			"a place there: the move writes no reply, leaves its thread as it was, wakes nobody, and it moves out again. A move " +
			"of a reply, or of an ask or a comment on a document's text, is 400 " +
			"NODE_OPERATION_INPUT, of a deleted comment 409 NODE_GONE, and of a post that is not the issue's or that a reader " +
			"cannot see 404 NOT_FOUND. The move changes no words, answer or thread of the post: its replies and the nodes under " +
			"it stay under it, and any writer this route admits moves it. A root with no under stays where it is on a move under " +
			"the issue without after. A write that leaves a check of the issue serving no requirement that is not gone is 409 " +
			"REQUIREMENT_HAS_CHECKS naming the checks, so a requirement and the checks that serve it alone are deleted, and " +
			"restored, in one write. change_kind gives a requirement, a check, a question or a comment of the issue that every reader " +
			"sees another of those four kinds where it stands: in the same write it makes an item of kind with the node's words, " +
			"right after the node under the node's parent, which for a reply is the ask or the comment it replies to; it moves each " +
			"row that stands under the node to the new item, in their order; it takes the node away as delete takes a requirement " +
			"or a check, a retraction an ask and DELETE /api/v2/comments/{id} a comment; and it writes a moved_to from the node to " +
			"the new item, so a read of the node names the new item in moved_to, a reply to the old ask is 409 POST_DELETED, and an " +
			"under that names the old item 400 UNDER_INPUT. Its answer names the new item as a create does. " +
			"kind is ask, comment, requirement or check, not the node's own. The op takes the members the new kind takes where it " +
			"is made: informed_by for a requirement and serves and fields for a check as create takes them, options, multiple, " +
			"urgency and asked_of for an ask as POST /api/v2/issues/{key}/asks takes them, and none for a comment; it takes no " +
			"text, under, after or of, and a member the new kind does not take is 400 NODE_OPERATION_INPUT. Only its author " +
			"changes the kind of a question or a comment, else 403 NOT_AUTHOR; a closed question is 409 NODE_GONE, an " +
			"ask that is no question 400 NODE_OPERATION_INPUT, and a question or a comment with a reply every reader sees, or a " +
			"question with an answer, 409 NODE_HAS_REPLIES. A reply that is no answer takes another kind; an answer, a post on a " +
			"document's text (400 NODE_OPERATION_INPUT) and a deleted comment (409 NODE_GONE) do not. A reply that not every reader " +
			"sees refuses nothing and stays under the old item. A requirement or a check changes kind on the terms of its delete, " +
			"and a new one is written as a create writes it. What the new item cannot hold is refused by name: 400 " +
			"NODE_NEEDS_SOURCE where it, or a row under it, would stand under a source its kind does not admit, as a requirement " +
			"at the top of the tree, and 409 REQUIREMENT_HAS_CHECKS where a check would serve no requirement. A change of kind " +
			"tells nobody: the words were there before. Its comment.created, comment.deleted, ask.opened and ask.resolved, and the " +
			"node.changed of a write whose ops are all change_kind, wake nobody, and the person a new question waits on finds it " +
			"in their Inbox. create {kind: supersession, under, of} supersedes a branch of the conversation. under is its head: an " +
			"ask, a comment or a message of the issue that every reader sees, else 400 NODE_NEEDS_SOURCE; of: answer makes the head the " +
			"current answer of the ask under names. The branch is the head, what stands under it, and each ask and comment that " +
			"responds to a row of the branch, with what stands under it; the read GET /api/v2/issues/{key}/tree?view=conversation names " +
			"it on each row. A supersession is written proposed, also by a credential that holds approve, and settle is a person's " +
			"agreement; there node takes op:N, the supersession that op N of the same write made. While its branch holds no " +
			"requirement that is not gone it supersedes the branch without an agreement, and with one the requirements wait for it. " +
			"settle, unsettle, delete and restore follow the rules above; text, set and move of one are 400 NODE_OPERATION_INPUT. A " +
			"head takes one supersession that is not gone, and an answer that replaces a superseded one is a new head: a second create " +
			"or restore is 409 SUPERSESSION_EXISTS. A closed issue is 409 ISSUE_CLOSED. Answers 200 one {address, state, revision} per op, " +
			"in order, as the store holds the node after the last op; the state of an ask or a comment is live. A write that " +
			"changes a node appends one node.changed event of the issue naming each requirement, check and supersession it changed and each " +
			"ask and comment it moved, its words, the node it stands under (the issue itself at the top of the tree), its state " +
			"before and after and the act, which for an ask or a comment is moved, and edited where nothing else says more, as for " +
			"a change of informed_by alone, which the event does not name. A node that the write leaves as it was is not in it, " +
			"also where its revision changed, as by a delete and a restore in one write. A write that changes none, the same " +
			"words again and a move that leaves a node where it stands included, appends none. A change_kind's node.changed names the " +
			"old and the new requirement or check and each row it moved, and no ask or comment it made or took away, which their own " +
			"events name. A person's write notifies the sessions a person's comment on the issue reaches and " +
			"the author session of each requirement, check and supersession it changed; a write that only moves asks and comments, and an " +
			"agent's write, notify nobody, and a move of a post is no reason to notify its author.",
		Recovery: core.RecoverableWrite[core.NodeOperationsRecovery]{Write: (&Server{Server: s}).writeNodeOperations, Replay: (&Server{Server: s}).replayNodeOperations, KeepsAnswer: true}.On(s),
		Resource: "node-operations", Kind: routing.KindCollection,
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: requestkit.NodeOperationsInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.NodeOperationsWritten{},
			Refusals: []routing.StatusBody{
				{Status: http.StatusConflict, Body: core.NodeChangedBody{}},
				{Status: http.StatusConflict, Body: core.RequirementHasChecksBody{}},
			},
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, core.IssueClosedRefusal,
			{Condition: apicode.NodeOperationInvalid, Code: apicode.NodeOperationInput},
			{Condition: apicode.NodeSourceIneligible, Code: apicode.NodeNeedsSource},
			conversationkit.AfterRefusal,
			{Condition: apicode.NodeRevisionMoved, Code: apicode.NodeChanged},
			{Condition: apicode.NodeHeadSuperseded, Code: apicode.SupersessionExists},
			{Condition: apicode.NodeMissing, Code: apicode.NotFound},
			{Condition: apicode.NodePostMissing, Code: apicode.NotFound},
			{Condition: apicode.NodeHeldGone, Code: apicode.NodeGone},
			{Condition: apicode.NodeHeldNotProposed, Code: apicode.NodeNotProposed},
			{Condition: apicode.NodeHeldNotSettled, Code: apicode.NodeNotSettled},
			{Condition: apicode.NodeHeldNotGone, Code: apicode.NodeNotGone},
			{Condition: apicode.NodeSettleWithoutApprove, Code: apicode.SettleNotPermitted},
			{Condition: apicode.NodeDeleteNotOwn, Code: apicode.DeleteNotPermitted},
			{Condition: apicode.NodeCheckFieldInvalid, Code: apicode.InvalidAttributeValue},
			{Condition: apicode.NodeCheckControlMissing, Code: apicode.NegativeControlRequired},
			{Condition: apicode.RequirementChecksStranded, Code: apicode.RequirementHasChecks},
			{Condition: apicode.NodeUnderItsOwnTree, Code: apicode.NodeUnderItself},
			{Condition: apicode.NodePostDeleted, Code: apicode.NodeGone},
			{Condition: apicode.NodePostNotMovable, Code: apicode.NodeOperationInput},
			{Condition: apicode.NodeCommentUnderMessage, Code: apicode.UnderInput},
			conversationkit.UnderRefusal,
			{Condition: apicode.NodeInformedByUnreadable, Code: apicode.InformedByUnreadable},
			{Condition: apicode.NodeHeldReplies, Code: apicode.NodeHasReplies},
			{Condition: apicode.NodePostNotOwn, Code: apicode.NotAuthor},
			{Condition: apicode.NodePostEnded, Code: apicode.NodeGone},
			core.AskInvalidRefusal, core.ValuePastBoundRefusal, core.AssigneeNotSignedInRefusal, conversationkit.BodyDecisionBlockRefusal,
		},
	}
})

func (s *Server) writeNodeOperations(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.NodeOperationsRecovery]) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.writeNodeOperations(w, r, recovery)
	}) {
		return
	}
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	input := core.V2Body[requestkit.NodeOperationsInput](r)
	proving, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	var writer model.Actor
	if proving.Credential.Holds(model.ScopePerson) {
		writer, ok = s.ActingPerson(w, r)
	} else {
		writer, ok = s.RequireActor(w, r, input.Actor)
	}
	if !ok {
		return
	}
	writer.Credential = proving.Credential
	if err := conversationnodes.CheckSize(input.Ops); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(key))
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	posts := s.PostsOfTree(r, key, writer)
	written, changed, err := (&Server{Server: s.Server}).ApplyNodeOperations(ctx, tx, writer, key, input.Ops, posts)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := core.NodeOperationsWritten{Nodes: make([]core.NodeOperationWritten, len(written))}
	for index, node := range written {
		answer.Nodes[index] = core.NodeOperationWritten{Address: node.Address(), State: node.State, Revision: node.Revision}
	}
	if err := recovery.Bind(ctx, tx, core.NodeOperationsRecovery{Issue: core.PointIssue{Key: key}, Answer: answer}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, slices.Concat(posts.Appended(), changed)...)
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) replayNodeOperations(w http.ResponseWriter, r *http.Request, point core.NodeOperationsRecovery, _ []byte) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	proving, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	var err error
	if proving.Credential.Holds(model.ScopePerson) {
		_, err = core.ActingPersonOf(r.Context(), s.Database(), proving, core.RequestSessionSent(r))
	} else {
		_, _, err = s.ResolveRecordedActor(r, proving, human, core.V2Body[requestkit.NodeOperationsInput](r).Actor)
	}
	if err != nil {
		w.Header().Del(contracts.IdempotencyReplayedHeader)
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, point.Answer)
}
