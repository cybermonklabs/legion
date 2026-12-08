package api

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// askRowColumns are docs.AskColumns plus the documents a block ask, a quoted anchor or an
// approval request names; every ask read carries whichever document applies. Queries selecting
// them read from askRowFrom.
const askRowColumns = docs.AskColumns + `, ba.id::text, ba.slug, ba.is_primary,
	aa.project_key, aa.slug, aa.name, aa.is_primary,
	pa.project_key, pa.slug, pa.name, pa.is_primary`

// askRowFrom is a var, not a const, because its anchor join is built from store.CastableUUID: a
// stored anchor resolves to the document its artifact_id casts to, whatever the spelling, and one
// whose artifact_id casts to no uuid resolves to no document instead of failing the read with
// SQLSTATE 22P02.
var askRowFrom = `from asks a
	left join artifacts ba on ba.id = a.block_artifact_id
	left join artifacts aa on aa.id = ` + store.CastableUUID(`a.anchor->>'artifact_id'`) + `
	left join artifacts pa on pa.id = (a.approval->>'artifact_id')::uuid`

// newestReply selects the newest comment in the thread of the ask aliased a: the one that
// committed last, since a comment's created_at is when its insert ran (migration 0065) and every
// comment insert first takes the owner's lock. lastReplyJoin reads it for every ask read, and a
// hand-back records its id, so both agree on which reply is newest.
const newestReply = `select c.id, c.author, c.created_at, c.turn from comments c
			where c.ask_id = a.id
			order by c.created_at desc, c.id desc
			limit 1`

// lastReplyJoin attaches the newest comment in the ask's thread as lr; the ask must be
// aliased a. askReadFrom reads the reply through it, for every read of an ask, and so do
// askWaitingOn below, the Inbox page's ask rows (meInboxPageRows, api/me_inbox.go) and the open
// approval requests a document reports (openApprovalAsksStatement, api/reviews.go).
const lastReplyJoin = `
		left join lateral (` + newestReply + `) lr on true`

// approvalMoved says the ask aliased a is an approval request a version moved past the version its
// agent last handed to the human. A request that names two documents is moved when either of them
// is: each document of approval.documents carries its own version and requested_version, and the
// first of them is the pair approval.version and approval.requested_version repeat.
// waitingOnExpression and describeAsk, which reads it for a reply's
// waiting_on (commentThreadTarget.waitingOnAfter), share it.
//
// An approval with no documents is a request as a build before requests held their documents
// wrote it (migration 20261102110100 filled them in each row with no event). Its one pair is
// approval.version and approval.requested_version, and it is moved when the second is below the
// first, as that build read it. Every stored row holds its documents (asks_approval_kind_check),
// so only a read at a cut meets such an approval, in the payload of an older event (the asks
// shadow), and every present read reads the documents alone: the case tests the key first, so a
// present read runs one path query for each row. A pair with no requested_version is from before
// migration 0064, which set it to the version the request named, so that request is not moved.
const approvalMoved = `(a.kind = 'approval'
		and case when a.approval ? 'documents'
			then jsonb_path_exists(a.approval, '$.documents[*] ? (@.requested_version < @.version)')
			else jsonb_path_exists(a.approval, '$ ? (@.requested_version < @.version)') end)`

// waitingOnExpression is the one turn rule every open-ask read, the Inbox order, a document's
// awaiting approval and the approval route's hand-back decision share; a reply's own waiting_on
// applies it to the reply it just inserted (commentThreadTarget.waitingOnAfter). A moved approval
// request waits on its agent until that agent hands its current version back. A hand-back records
// the reply that was newest when it ran (handed_back_reply_id), so the request waits on the human
// until a newer reply's turn decides it. Every other ask follows its newest reply's turn.
const waitingOnExpression = `case
	when ` + approvalMoved + `
	then 'agent'
	when a.kind = 'approval' and lr.id = a.handed_back_reply_id
	then 'human'
	else coalesce(lr.turn, 'human')
end`

// askedOfPersonExpression is the one rule for which person a question reaches
// (asks.AskedOfPersonExpression, which spells it, and says why it lives below api): the person
// somebody handed it to, the assignee of its issue until somebody does, and the default assignee
// of the question's project while the issue holds nobody - or where there is no issue at all,
// which is a question on a project document.
//
// Seven reads of this package share it. One is askReadColumns below, the column list every ask
// read selects: the open-ask rows (openAskRowColumns, which GET /api/v1/inbox, GET
// /api/v1/me/inbox and GET /api/v1/asks/open select), one ask, an issue's ask list, a document's
// ask list (api/asks.go) and the decisions read (api/decisions.go). The other six write it into a
// statement of their own: the Inbox read's person filter (?assignee=, listInbox in api/inbox.go),
// the open-asks read's person filter (?waiting_on=, listOpenAsks in api/asks.go), the open ask
// the Replies list leaves out, since the Inbox already lists it (myRepliesOwner in
// api/replies.go), the read the hand-on route takes before it writes, which is whom the question
// waited on until then (putAskAskedOf in api/ask_asked_of.go), the person a write that opens a
// question answers with (askWaitingOnPerson below), and the asks GET /api/v1/me/inbox lists as
// waiting on its person (meInboxPageRows in api/me_inbox.go). Three more, outside this package,
// are the answer's catch-up of an ask an older build created (inboxwrite.ReadAsk), the create's
// delivery to the person the ask waits on (inboxwrite.Record), and the move of that person by the
// writes that change who an ask waits on (inboxwrite.QueueMoveWaiting).
//
// It names the ask a, its issue i and its project p, so every query reading it joins all three
// the way askReadFrom does, the ask's own document among them: a question owned by an issue has
// no document row and one owned by a document has no issue row, so the project is reached
// through coalesce(i.project_key, ar.project_key). A query that reads the expression without
// those joins fails at run time rather than at compile time, which is why
// TestOneExpressionDecidesWhoWaits drives the routes behind the reads and
// TestTheWriteNamesThePerson the writes behind askWaitingOnPerson; the joins themselves are
// askedOfPersonJoins below, which every statement reading the expression builds its FROM clause
// from - the Inbox's person filter through askReadFrom, as it sits in the statement that
// selects askReadColumns.
//
// The expression spans three tables, so no index on issues.assignee
// (store/migrations/0034_issue_assignee.up.sql:6) serves a filter on it.
const askedOfPersonExpression = asks.AskedOfPersonExpression

// ownerProjectJoin attaches the projects row as p for a row already joined to its issue as i and
// its document as ar. Both askedOfPersonJoins, through asks.AskedOfPersonJoins, and projectOfComment
// (api/project_scope.go) append it, so the join has one spelling across the module, the one in
// asks (asks.OwnerProjectJoin).
const ownerProjectJoin = asks.OwnerProjectJoin

// askedOfPersonJoins are the three tables askedOfPersonExpression reads beside the ask aliased
// a (asks.AskedOfPersonJoins): its issue as i, its own document as ar, and the project of
// whichever of the two owns it as p. Seven FROM clauses of this package carry them - askReadFrom
// and askWaitingOnPerson below, the opened-since read of listOpenAsks (api/asks.go), the
// not-exists subquery of myRepliesOwner (api/replies.go), the read putAskAskedOf takes before it
// writes (api/ask_asked_of.go), the Inbox page's ask rows (meInboxPageRows in api/me_inbox.go)
// and projectOfAsk (api/project_scope.go) - and each builds them from this one text, so the rule
// and the tables it names move together. askReadFrom serves three of the eight reads,
// askReadColumns and the two person filters, the Inbox's and the open-asks read's, each in the
// statement that selects askReadColumns. TestOneExpressionDecidesWhoWaits holds them to this one
// spelling as it holds the expression to its own.
//
// The project is reached through either owner the way this repository already reads a
// question's project (api/inbox.go, api/asks.go, projectListQuery in api/projects.go).
const askedOfPersonJoins = asks.AskedOfPersonJoins

// askItemRefExpression is the SPA item route of the ask aliased a, whose issue is aliased i and
// whose project document is aliased ar: an issue ask's `/issues/<key>/asks/<id>`, which lands an
// anchored ask on its document and an unanchored one on its Conversation turn (the bare issue page
// reads no `?ask=`), or a document ask's `?ask=` link. listOpenAsks and listMyAnswers share it.
const askItemRefExpression = `case
	when i.key is not null then '/issues/' || i.key || '/asks/' || a.id::text
	else '/projects/' || ar.project_key || '/documents/' || ar.slug || '?ask=' || a.id::text
end`

// askWaitingOn reads whom the open ask askID waits on, for the approval route's hand-back decision.
func askWaitingOn(ctx context.Context, q queryer, askID string) (string, error) {
	var waitingOn string
	if err := q.QueryRow(ctx, `select `+waitingOnExpression+`
		from asks a`+lastReplyJoin+`
		where a.id = $1 and a.state = 'open'`, askID).Scan(&waitingOn); err != nil {
		return "", fmt.Errorf("read ask waiting_on: %w", err)
	}
	return waitingOn, nil
}

// askWaitingOnPerson reads the person a question on owner reaches, for a write that opens one or
// hands an approval request back and must name that person on its answer. askedOf is the
// question's own asked_of as the write leaves it: nil for a question the write opens, and the
// open request's stored field for one it hands back, which a hand-back does not touch. It is the
// one rule every read of that person shares (askedOfPersonExpression) over the three tables that
// rule names beside the ask - its issue, its own document and the project of whichever of the
// two owns it, the joins askReadFrom makes - read against a row of one holding the ask's three
// columns rather than against the stored ask: the writes of both callers are queued on the
// ledger (docs.Ledger), so the row a write opens is not there until Commit, and the read runs in
// the read phase, under the owner's lock the caller holds, before anything is written. The
// person is scanned into a string: the foreign keys, asks_one_owner and the not-null
// projects.default_assignee leave no question reaching nobody, so a null here is a broken
// invariant and fails the scan rather than answering a missing field.
//
// It is deliberately not the whole of askReadColumns: a write's answer needs this one field,
// and the two functions that call it (openAsk in api/asks.go, requestApproval in api/reviews.go)
// already hold the ask they wrote. A route whose answer is a full ask read back - the hand-on's -
// reads it through loadAsk instead.
func askWaitingOnPerson(ctx context.Context, q queryer, owner owner, askedOf *string) (string, error) {
	var person string
	if err := q.QueryRow(ctx, `select `+askedOfPersonExpression+`
		from (select $1::text as asked_of, $2::text as issue_key, $3::uuid as artifact_id) a`+askedOfPersonJoins,
		askedOf, owner.IssueKey, owner.ArtifactID).Scan(&person); err != nil {
		return "", fmt.Errorf("read ask waiting_on_person: %w", err)
	}
	return person, nil
}

// askReadColumns are askRowColumns plus the newest comment in the ask's thread. WaitingOn derives
// from that reply with the moved and newly handed-back approval-request overrides in
// waitingOnExpression, aliased waiting_on so a query ordering by it (the Inbox) names the column
// rather than evaluating the rule a second time; LastReply still names the newest comment.
// WaitingOnPerson is askedOfPersonExpression, the person that turn waits on, aliased
// waiting_on_person for the same reason; every project names a default assignee, so it is null
// only for a question whose project row the read could not reach. node_answer is the ask's
// answer state as its node holds it (asks.NodeAnswerColumn), which scanAskRead lays over the row's:
// every read of an answer reads the node (R3). Queries selecting them read from askReadFrom.
// Event payloads are built from askRowColumns instead: they carry none of the three. So is the
// read a transition decides on under its owner's lock (readAskForTransition), whose state is the
// row's, as the one writer of an answer state checks the state it moves from against the row
// (asks.Settle, Change.From).
var askReadColumns = askRowColumns + `, lr.author, lr.created_at, ` + waitingOnExpression +
	` as waiting_on, ` + askedOfPersonExpression + ` as waiting_on_person, ` + asks.NodeAnswerColumn("a") + ` as node_answer`

// askOpenOf is how a statement that reads open asks across owners - the Inbox (listInbox), the
// Ask rows of the one read (meInboxPageRows), the asks the Replies list leaves out for them
// (myRepliesOwner), a session's or a project's open asks (listOpenAsks) and the open approval
// requests of a list of documents (openApprovalAsksStatement) - picks the open ask aliased ask: its
// row's state open, which the partial index asks_open (0001) holds, so the index picks the
// candidates out of every ask stored, and its node's state open (asks.NodeStateOf), which decides
// (R3). An ask its node holds anything but open is never picked. The two agree outside a roll;
// inside its window the row is the newer of the two, written by a process of the release before
// and not yet stated on the node by the decisions step's catch-up, so an ask that process answered
// is left out until then.
func askOpenOf(ask string) string {
	return ask + `.state = '` + asks.StateOpen + `' and ` + asks.NodeStateOf(ask) + ` = '` + asks.StateOpen + `'`
}

// askSearchTextOf is the text of the ask aliased ask that a search hit shows (search's txt
// lateral) and an answer is given to read for the hit (goingItemTextQuery): its question, a space,
// and ask_search_suffix of its options and of its answer as its node holds it
// (asks.NodeAnswerJSONOf), as every read of an answer reads the node (R3).
//
// The vector search ranks the ask by is still built from its row (asks_search, over asks.answer:
// migrations 0087 and 20261120021308). The row is the node's projection, which the one writer of
// an answer state writes in the same transaction (asks.Settle), so the two hold the same words but
// in two cases: inside a roll's window, where a process of the release before wrote the row alone
// and the decisions step's catch-up has not stated it on the node yet, and on an ask its node holds
// resolved, whose row keeps the answer it held, which no read shows. A query can match such words,
// and the hit then shows the question and the options without them; the vector ranks and shows no
// answer, and moving it onto the node would take a trigger over graph_tuples and a rewrite of every
// ask's vector, a migration of its own.
func askSearchTextOf(ask string) string {
	return ask + `.question || ' ' || ask_search_suffix(` + ask + `.options, ` + asks.NodeAnswerJSONOf(ask) + `)`
}

// askReadFrom is askRowFrom with the three joins askedOfPersonExpression reads beside the ask
// (askedOfPersonJoins) and the ask's newest reply. A query over it that wants the issue's or
// the document's own columns reads them from those joins rather than joining either table
// again, as the Inbox read does.
var askReadFrom = askRowFrom + askedOfPersonJoins + lastReplyJoin

// nullableAskArtifactRef holds the nullable columns of one optional document an ask names - a
// quoted anchor's or an approval request's artifact_id, both resolved through a left join that
// may find no row. artifact is nil exactly when the join found none.
type nullableAskArtifactRef struct {
	project, slug, name *string
	primary             *bool
}

func (ref nullableAskArtifactRef) artifact() *model.AskAnchorArtifact {
	if ref.project == nil {
		return nil
	}
	return &model.AskAnchorArtifact{
		Project: *ref.project, Slug: *ref.slug, Name: *ref.name, Primary: *ref.primary,
	}
}

// scanAskRow decodes one askRowColumns row; extra receives the columns after them.
func scanAskRow(row pgx.Row, extra ...any) (model.Ask, error) {
	var blockArtifactID, blockArtifactSlug *string
	var blockArtifactPrimary *bool
	var anchor, approval nullableAskArtifactRef
	ask, err := docs.ScanAsk(
		row,
		append(
			[]any{
				&blockArtifactID,
				&blockArtifactSlug,
				&blockArtifactPrimary,
				&anchor.project,
				&anchor.slug,
				&anchor.name,
				&anchor.primary,
				&approval.project,
				&approval.slug,
				&approval.name,
				&approval.primary,
			},
			extra...,
		)...,
	)
	if err != nil {
		return model.Ask{}, err
	}
	if blockArtifactID != nil {
		ask.BlockArtifact = &model.AskBlockArtifact{
			ID: *blockArtifactID, Slug: *blockArtifactSlug, Primary: *blockArtifactPrimary,
		}
	}
	ask.AnchorArtifact = anchor.artifact()
	ask.ApprovalArtifact = approval.artifact()
	return ask, nil
}

// attachAskBacklinkCounts reads every listed ask's inbound graph-edge count in one query. The
// count is nullable on model.Ask because mutation responses do not pay for it; list and detail
// readers always set it, including zero. An ask's own clarification replies are inbound edges
// too (`graph_edges`' `replies_to` arm), and the card renders that thread inline directly
// below the count, so they are not what "referenced by" counts.
func attachAskBacklinkCounts(ctx context.Context, q queryer, who model.Actor, asks []*model.Ask) error {
	if len(asks) == 0 {
		return nil
	}
	counts, err := refs.BacklinkCounts(ctx, q, who, "ask", distinctAskIDs(asks), refs.AskBacklinkExclusions)
	if err != nil {
		return err
	}
	applyAskBacklinkCounts(asks, counts)
	return nil
}

// applyAskBacklinkCounts stamps each ask with its count, zero included, from what the count
// query answered: attachAskBacklinkCounts for one ask, and queueAskDetails for every list of
// asks.
func applyAskBacklinkCounts(asks []*model.Ask, counts map[string]int) {
	for _, ask := range asks {
		count := counts[ask.ID]
		ask.ReferencedByCount = &count
	}
}

// queueAskDetails queues in b what every listed ask carries beside its row - its identity event,
// its inbound graph-edge count, and the part ids of its options and of its answer with its part
// revision - and returns the apply that stamps them onto the asks once the batch is closed. The
// three statements are queued in that order wherever an ask is read: the issue read queues them
// beside its other reads (readIssueDetails), the open-ask rows beside their approval gates
// (finishOpenAskRows), and a read of its own sends them as a batch of its own (loadAskDetails). A
// read a person is shown queues the asks' rewrites after them (queueAskReadDetails). No ask queues
// nothing and its apply stamps nothing. A node kind refs
// declares no counting arms for is refused as the count is queued, which queues nothing and
// answers nothing itself, so the apply reports that refusal. A read at a cut, which ctx carries,
// queues its identity event alone and stamps nothing else: the reference graph keeps no history,
// no record gives an ask's parts at a cut (reason P, leaveOutAskParts), and a past-time answer
// leaves out the count and the parts (askFieldsAtTheCut, eventPageAtTheCut).
func queueAskDetails(ctx context.Context, b *pgx.Batch, who model.Actor, asks []*model.Ask) func() error {
	askIDs := distinctAskIDs(asks)
	openedEventIDs := make(map[string]int64, len(askIDs))
	events.QueueOpenedEventIDs(ctx, b, askIDs, openedEventIDs)
	if _, atCut := asof.CutFrom(ctx); atCut {
		return func() error { return applyOpenedEventIDs(asks, openedEventIDs) }
	}
	counts := map[string]int{}
	partIDs := make([]refs.AskIDs, len(asks))
	countsErr := refs.QueueBacklinkCounts(ctx, b, who, "ask", askIDs, refs.AskBacklinkExclusions, counts)
	refs.QueueAskPartIDs(b, asks, partIDs)
	return func() error {
		if countsErr != nil {
			return countsErr
		}
		if err := applyOpenedEventIDs(asks, openedEventIDs); err != nil {
			return err
		}
		applyAskBacklinkCounts(asks, counts)
		applyAskPartIDs(asks, partIDs)
		return nil
	}
}

// queueAskReadDetails is queueAskDetails for a read of asks a person is shown - the open-ask rows
// of the Inbox and of the full-card open asks (finishOpenAskRows), an owner's asks, the issue
// read's open asks, the /api/v2 ask reads - which carries each ask's rewrite too
// (text_rewrites.go); the one read's Ask rows read the same rewrites in its own statement
// (meInboxPageReads). An event payload's asks carry no rewrite, so their read queues none. A read
// at a cut queues no rewrite either: ask_rewrites keeps only each ask's newest run and whether it
// still runs is a read of now, so a past-time answer leaves the rewrite out (askFieldsAtTheCut).
func queueAskReadDetails(ctx context.Context, b *pgx.Batch, who model.Actor, asks []*model.Ask) func() error {
	apply := queueAskDetails(ctx, b, who, asks)
	if _, atCut := asof.CutFrom(ctx); atCut {
		return apply
	}
	rewrites := map[string]model.TextRewrite{}
	queueAskRewrites(b, distinctAskIDs(asks), rewrites)
	return func() error {
		if err := apply(); err != nil {
			return err
		}
		applyAskRewrites(asks, rewrites)
		return nil
	}
}

// loadAskDetails sends queueAskDetails's statements as a batch of their own on q, for an ask read
// that queues nothing else: an event payload's asks, and the ask a /api/v2 write answers. The
// batch holds q's connection until its results close, so nothing else reads the database in
// between.
func loadAskDetails(ctx context.Context, q queryer, who model.Actor, asks []*model.Ask) error {
	return sendAskDetails(ctx, q, who, asks, queueAskDetails)
}

// loadAskReadDetails is loadAskDetails for a read a person is shown (queueAskReadDetails): an
// owner's asks and the /api/v2 ask reads.
func loadAskReadDetails(ctx context.Context, q queryer, who model.Actor, asks []*model.Ask) error {
	return sendAskDetails(ctx, q, who, asks, queueAskReadDetails)
}

// sendAskDetails sends what queue queues for asks, read for who, as a batch of its own on q, and
// applies it.
func sendAskDetails(ctx context.Context, q queryer, who model.Actor, asks []*model.Ask,
	queue func(context.Context, *pgx.Batch, model.Actor, []*model.Ask) func() error) error {
	batch := &pgx.Batch{}
	apply := queue(ctx, batch, who, asks)
	if batch.Len() == 0 {
		return nil
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	return apply()
}

// attachAskPartIDs reads, in one query over `ask_blocks`, the part id of every listed ask's
// options and answer and the ask's current part revision (`refs.AskPartIDs`), so every read
// that shows an ask's options shows the reference of each: `dispatch://<key>/ask/<id>#b-<part
// id>`, pinned to the ask's `revision` with `@v<N>`. It is read beside attachAskBacklinkCounts,
// which every list and detail read of an ask already pays for, and never by a write, whose
// answer carries no id. A list of asks reads the same ids in its own batch instead
// (queueAskDetails, over refs.QueueAskPartIDs).
//
// Which option or answer each stored part stands for, and what an ask the index has not reached
// or an option no part stands for carries, is refs.AskPartIDs'.
func attachAskPartIDs(ctx context.Context, q queryer, asks []*model.Ask) error {
	if len(asks) == 0 {
		return nil
	}
	partIDs, err := refs.AskPartIDs(ctx, q, asks)
	if err != nil {
		return err
	}
	applyAskPartIDs(asks, partIDs)
	return nil
}

// applyAskPartIDs stamps each ask with the ids read for it, in the asks' own order: the part id
// of each of its options and of its answer, and the revision its parts have reached. Both halves
// of the read end here - attachAskPartIDs for one ask or a read of its own, queueAskDetails for
// a list read in a batch.
func applyAskPartIDs(asks []*model.Ask, partIDs []refs.AskIDs) {
	for index, ask := range asks {
		ask.Revision = partIDs[index].Revision
		for option := range ask.Options {
			ask.Options[option].ID = partIDs[index].Options[option]
		}
		if ask.Answer != nil {
			ask.Answer.ID = partIDs[index].Answer
		}
	}
}

// attachAskReadFields is what the read of one ask (getAsk) attaches beyond its row: its inbound
// graph-edge count (attachAskBacklinkCounts) and the part ids of its options and of its answer
// with its part revision (attachAskPartIDs). A write attaches none. That read takes the ask's
// rewrite from the statement that reads its edits (loadAskEditsAndRewrite). A list of asks reads
// the same fields and the rewrite, with their identity events, in one batch instead
// (queueAskReadDetails, loadAskReadDetails). A read at a cut reads none of them, as
// queueAskReadDetails reads none.
func attachAskReadFields(ctx context.Context, q queryer, who model.Actor, asks []*model.Ask) error {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return nil
	}
	if err := attachAskBacklinkCounts(ctx, q, who, asks); err != nil {
		return err
	}
	return attachAskPartIDs(ctx, q, asks)
}

func (s *server) loadAskAnchorArtifact(
	ctx context.Context,
	q queryer,
	artifactID string,
) (*model.AskAnchorArtifact, error) {
	var artifact model.AskAnchorArtifact
	if err := q.QueryRow(ctx, `
		select coalesce(project_key, ''), slug, name, is_primary
		from artifacts
		where id = $1
	`, artifactID).Scan(&artifact.Project, &artifact.Slug, &artifact.Name, &artifact.Primary); err != nil {
		return nil, err
	}
	return &artifact, nil
}

// scanAskRead decodes one askReadColumns row; its state, answer and resolution are its node's
// (asks.NodeAnswer.ApplyTo), an open ask gets WaitingOn from waitingOnExpression, WaitingOnPerson
// comes from askedOfPersonExpression, the three steps that end at the project's default assignee,
// and the newest reply is returned separately (nil when the thread is empty). A stored value that
// does not decode - a column of the row, the answer its node holds, or the newest reply's author -
// answers a docs.UndecodableAskError naming the ask, as docs.ScanAsk answers one for the row.
func scanAskRead(row pgx.Row, extra ...any) (model.Ask, *model.AskLastReply, error) {
	var replyAuthor []byte
	var repliedAt *time.Time
	var turn string
	var waitingOnPerson *string
	var nodeAnswer []byte
	ask, err := scanAskRow(row, append([]any{&replyAuthor, &repliedAt, &turn, &waitingOnPerson, &nodeAnswer}, extra...)...)
	if err != nil {
		return model.Ask{}, nil, err
	}
	node, err := asks.ReadNodeAnswer(nodeAnswer)
	if err != nil {
		return model.Ask{}, nil, &docs.UndecodableAskError{AskID: ask.ID, Value: "node's answer", Err: err}
	}
	node.ApplyTo(&ask)
	if ask.State == "open" {
		ask.WaitingOn = turn
	}
	if waitingOnPerson != nil {
		ask.WaitingOnPerson = *waitingOnPerson
	}
	if repliedAt == nil {
		return ask, nil, nil
	}
	var reply model.AskLastReply
	if err := json.Unmarshal(replyAuthor, &reply.Author); err != nil {
		return model.Ask{}, nil, &docs.UndecodableAskError{AskID: ask.ID, Value: "newest reply's author", Err: err}
	}
	reply.CreatedAt = timestampValue(*repliedAt)
	return ask, &reply, nil
}

// askOwnerIssue is the issue an open-ask row stands on: its key and title, and the issue's own
// assignee, which is not the person the question reaches - a question on an issue nobody holds
// carries a null assignee here and its project's default assignee as the row's waiting_on_person.
type askOwnerIssue struct {
	Key      string  `json:"key"`
	Title    string  `json:"title"`
	Assignee *string `json:"assignee"`
}

// askOwnerDocument is the project document an open-ask row stands on, for a question no issue
// owns.
type askOwnerDocument struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
}

// askThread is the initial data a card renders beside an ask: its reply chain, the rewordings
// the question went through, its answers, and the sessions it reaches. Every open-ask row and an
// issue's ask list asked for a thread both carry one per ask, so a client renders a thread
// without a fetch per ask. `answers` is empty on an open-ask row, which has none; the issue ask
// list fills it for the answered asks on the page.
type askThread struct {
	Replies   []shapedComment           `json:"replies"`
	Edits     []askEditRead             `json:"edits"`
	Answers   []model.AskAnswerWithTree `json:"answers"`
	Followers []model.AskFollower       `json:"followers"`
	askReach
}

// askReach is who besides the followers a person's answer and replies on an ask reach: the
// session holding the claim on the ask's issue (the outbox's claimant route) and the issue's
// route, a session or a role holder. The embedded model.IssueRouteReach is that route's reach
// right now (routeRoster.reach, the same the issue reads carry): RouteStatus says whether the
// route reaches anyone (live, no_holder, or unknown when the listener did not answer), and
// RouteHolder is the session it reaches while live, so a reader can count a session that is both
// claimant and route holder once and tell an unreachable route from one it cannot see.
// Claimant is null while nobody or a person holds the claim; Route, RouteStatus and RouteHolder
// while the issue has no route; RouteHolder whenever RouteStatus is not live; and all four on a
// project document's ask, which has no issue. The single-ask read and every askThread carry it
// at the same keys.
type askReach struct {
	Claimant *string `json:"claimant"`
	Route    *string `json:"route"`
	model.IssueRouteReach
}

// openAskRow is the row that every full-card read of open asks answers, built here and
// nowhere else: the ask rows of GET /api/v1/inbox (listInbox) and of GET /api/v1/me/inbox (an
// Ask entry's row, readAsks and meInboxAsks), and the rows of GET /api/v1/asks/open?thread=1
// (listOpenAsks), which carry that read's extras beside it (openAskThreadRow). It is the
// ask shaped for display, the issue or project document it stands on, the issue's priority and the
// priority that issue resolves to, the newest reply in its thread, the approval gate of its issue,
// the reader's own snooze and the thread a card renders. scanOpenAskRow reads one out of
// openAskRowColumns, and finishOpenAskRows adds its details, its gate and its thread for a read
// that reads them on the pool.
type openAskRow struct {
	shapedAsk
	Issue    *askOwnerIssue    `json:"issue,omitempty"`
	Document *askOwnerDocument `json:"document,omitempty"`
	Priority *int              `json:"priority"`
	// ResolvedPriority and PriorityFrom are the ask's issue's (model.Issue's): the priority it
	// resolves to (refs.IssuePriorityTerms: its own, else the nearest issue's above it) and the
	// issue that priority comes from. Both are null on a project document's ask, which has no
	// issue. The Inbox page bands its rows by the first.
	ResolvedPriority *int                `json:"resolved_priority"`
	PriorityFrom     *string             `json:"priority_from"`
	LastReply        *model.AskLastReply `json:"last_reply"`
	// ApprovalGate is the approval gate of the ask's issue, which finishOpenAskRows reads in the
	// ask-details batch (queueApprovalGates) and GET /api/v1/me/inbox in its one statement
	// (meInboxGateReads). A project document's ask has no issue and no gate.
	ApprovalGate []model.ApprovalGateLine `json:"approval_gate,omitempty"`
	// SnoozedUntil is the caller's own snooze on this row, null when they have not snoozed it.
	// It is surfaced, never filtered: the row stays in everyone's list including its snoozer's,
	// who folds it away while this moment is still ahead and sees it again once it passes.
	SnoozedUntil *string   `json:"snoozed_until"`
	Thread       askThread `json:"thread"`
}

// openAskRowColumns are askReadColumns plus what an open-ask row carries beside the ask: its
// issue's key, title, assignee and priority, its project document's project, slug and name, the
// reader's snooze, and the priority its issue resolves to with that priority's source
// (refs.IssuePriorityColumns), in the order scanOpenAskRow reads them. A statement selecting them
// reads from openAskRowFrom and refs.IssuePriorityJoin, over refs.IssuePriorityTerms climbed from
// a `subjects` that holds the issue of every ask it can select, so the walk climbs once for the
// statement and no listed ask reads a resolved priority of null for want of a climb.
var openAskRowColumns = askReadColumns + `,
		       i.key, i.title, i.assignee, i.priority, ar.project_key, ar.slug, ar.name,
		       sn.snoozed_until, ` + refs.IssuePriorityColumns

// openAskRowFrom is askReadFrom and the snooze of the reader whose canonical login the statement
// binds at snoozer, which an empty login finds none of. The issue and the document
// openAskRowColumns read are askReadFrom's own joins, i and ar, so a statement over it joins
// neither table again.
func openAskRowFrom(snoozer string) string {
	return askReadFrom + `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = ` + snoozer
}

// scanOpenAskRow decodes one openAskRowColumns row; extra receives the columns selected after
// them. What the row carries beside it is its caller's to add: finishOpenAskRows for a read that
// reads it on the pool, and meInboxAsks for the one read, whose statement read it already.
func scanOpenAskRow(row pgx.Row, extra ...any) (openAskRow, error) {
	var listed openAskRow
	var issueKey, issueTitle, issueAssignee, documentProject, documentSlug, documentName *string
	var snoozedUntil *time.Time
	ask, reply, err := scanAskRead(row, append([]any{
		&issueKey, &issueTitle, &issueAssignee, &listed.Priority, &documentProject, &documentSlug, &documentName, &snoozedUntil,
		&listed.ResolvedPriority, &listed.PriorityFrom,
	}, extra...)...)
	if err != nil {
		return openAskRow{}, err
	}
	listed.Ask = ask
	listed.LastReply = reply
	if snoozedUntil != nil {
		stamp := timestampValue(*snoozedUntil)
		listed.SnoozedUntil = &stamp
	}
	if issueKey != nil {
		listed.Issue = &askOwnerIssue{Key: *issueKey, Title: *issueTitle, Assignee: issueAssignee}
	}
	if documentProject != nil {
		listed.Document = &askOwnerDocument{Project: *documentProject, Slug: *documentSlug, Name: *documentName}
	}
	return listed, nil
}

// finishOpenAskRows adds to rows, read for who, what each carries beside its row: the details a
// read of asks a person is shown carries (queueAskReadDetails, the rewrite among them) and the
// approval gate of each row's issue (queueApprovalGates), read in one batch, then the thread a card
// renders (loadAskThreads), and last each row's shape. The rows and the threads under them are one
// read of the stored trees: each registers its texts with reader, which the caller resolves once
// its answer is whole and its rows will not move again. It reads on the pool, never inside a
// transaction, because the reach read ends with a listener call.
func (s *server) finishOpenAskRows(ctx context.Context, who model.Actor, rows []*openAskRow, reader *displayTreeReader) error {
	asks := make([]*model.Ask, len(rows))
	askIDs := make([]string, len(rows))
	var issueKeys []string
	for index, row := range rows {
		asks[index] = &row.Ask
		askIDs[index] = row.ID
		if row.Issue != nil {
			issueKeys = append(issueKeys, row.Issue.Key)
		}
	}
	batch := &pgx.Batch{}
	applyDetails := queueAskReadDetails(ctx, batch, who, asks)
	gates := queueApprovalGates(ctx, batch, issueKeys)
	if batch.Len() != 0 {
		if err := s.deps.Store.Pool.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
	}
	if err := applyDetails(); err != nil {
		return err
	}
	threads, err := s.loadAskThreads(ctx, who, askIDs, reader)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Issue != nil {
			row.ApprovalGate = gates[row.Issue.Key]
		}
		row.Thread = threads[row.ID]
		// The row's shape is taken once the ask is final: queueAskReadDetails has just written the
		// part ids of its options and of its answer into the row these fields stand in front of.
		row.shape(reader)
	}
	return nil
}
