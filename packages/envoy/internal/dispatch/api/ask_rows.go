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
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// askWaitingOn reads whom the open ask askID waits on, for the approval route's hand-back decision.
func askWaitingOn(ctx context.Context, q queryer, askID string) (string, error) {
	var waitingOn string
	if err := q.QueryRow(ctx, `select `+inboxsql.WaitingOnExpression+`
		from asks a`+inboxsql.LastReplyJoin+`
		where a.id = $1 and a.state = 'open'`, askID).Scan(&waitingOn); err != nil {
		return "", fmt.Errorf("read ask waiting_on: %w", err)
	}
	return waitingOn, nil
}

// askWaitingOnPerson reads the person a question on owner reaches, for a write that opens one or
// hands an approval request back and must name that person on its answer. askedOf is the
// question's own asked_of as the write leaves it, including a recipient selected at creation.
// It uses the rule every read of that person shares (askedOfPersonExpression) over the three tables that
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
	if err := q.QueryRow(ctx, `select `+inboxsql.AskedOfPersonExpression+`
		from (select $1::text as asked_of, $2::text as issue_key, $3::uuid as artifact_id) a`+inboxsql.AskedOfPersonJoins,
		askedOf, owner.IssueKey, owner.ArtifactID).Scan(&person); err != nil {
		return "", fmt.Errorf("read ask waiting_on_person: %w", err)
	}
	return person, nil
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

// askSearchPiecesOf uses the same fields, null rules and joining spaces as askSearchTextOf.
// Separators are pieces of their own, so joining fields cannot manufacture a task or comment.
// The pmdoc reader verifies their byte-for-byte concatenation against txt.text before using them.
func askSearchPiecesOf(ask string) string {
	return `(with answer as (select ` + asks.NodeAnswerJSONOf(ask) + ` as value),
	options as (
	  select value, ord from jsonb_array_elements(case when jsonb_typeof(` + ask + `.options) = 'array' then ` + ask + `.options else '[]'::jsonb end) with ordinality as o(value, ord)
	), selected as (
	  select s.value, row_number() over (order by s.ord) as ord
	  from answer, jsonb_array_elements_text(case when jsonb_typeof(answer.value->'selected') = 'array' then answer.value->'selected' else '[]'::jsonb end) with ordinality as s(value, ord)
	  where s.value is not null
	), pieces as (
	  select 0 as section, 0::bigint as n, 0 as part, ` + ask + `.question as value
	  union all select 1, 0, 0, ' '
	  union all select 2, ord, 0, case when ord > 1 then ' ' else '' end from options
	  union all select 2, ord, 1, value->>'label' from options
	  union all select 2, ord, 2, case when value->>'label' is not null and value->>'description' is not null then ' ' else '' end from options
	  union all select 2, ord, 3, value->>'description' from options
	  union all select 3, 0, 0, ' '
	  union all select 4, 0, 0, coalesce(value->>'text', '') from answer
	  union all select 5, 0, 0, ' '
	  union all select 6, ord, 0, case when ord > 1 then ' ' else '' end from selected
	  union all select 6, ord, 1, value from selected
	)
	select array_agg(value order by section, n, part) from pieces where value is not null)`
}

// askReadFromByKey has the joins of inboxsql.AskReadFrom, each a lateral probe of one key: the
// activity page reads a page of asks by id, and a probe per ask reads no whole owner or document
// table, as a hash of the plain joins would.
var askReadFromByKey = `from asks a
	left join lateral (select id, slug, is_primary from artifacts where id = a.block_artifact_id limit 1) ba on true
	left join lateral (select project_key, slug, name, is_primary from artifacts where id = ` + store.CastableUUID(`a.anchor->>'artifact_id'`) + ` limit 1) aa on true
	left join lateral (select project_key, slug, name, is_primary from artifacts where id = (a.approval->>'artifact_id')::uuid limit 1) pa on true
	left join lateral (select key, project_key, assignee from issues i where i.key = a.issue_key limit 1) i on true
	left join lateral (select project_key from artifacts ar where ar.id = a.artifact_id limit 1) ar on true
	left join lateral (select default_assignee from projects p where p.key = ` + inboxsql.AskOwnerProject + ` limit 1) p on true
	` + inboxsql.LastReplyJoin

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

// attachAskBacklinkCounts reads every listed ask's inbound graph-edge count in one statement
// (refs.QueueAskBacklinkCounts). The count is nullable on model.Ask because mutation responses do
// not pay for it; list and detail readers always set it, including zero. An ask's own
// clarification replies are inbound edges too (`graph_edges`' `replies_to` arm), and the card
// renders that thread inline directly below the count, so they are not what "referenced by"
// counts.
func attachAskBacklinkCounts(ctx context.Context, q queryer, who model.Actor, asks []*model.Ask) error {
	if len(asks) == 0 {
		return nil
	}
	counts := map[string]int{}
	batch := &pgx.Batch{}
	if err := refs.QueueAskBacklinkCounts(ctx, batch, who, distinctAskIDs(asks), counts); err != nil {
		return err
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	applyAskBacklinkCounts(asks, counts)
	return nil
}

// applyAskBacklinkCounts stamps each ask with its count, zero included, from what the count
// query answered: attachAskBacklinkCounts for the Decisions page's asks, and
// queueAskCountsAndParts for one ask and for every other list of asks.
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
// beside its other reads (readIssueDetails), and a read of its own sends them as a batch of its
// own (loadAskDetails). A read a person is shown queues the asks' rewrites after them
// (queueAskReadDetails). No ask queues nothing and its apply stamps nothing. A node kind refs
// declares no counting arms for is refused as the count is queued, which queues nothing and
// answers nothing itself, so the apply reports that refusal. A read at a cut, which ctx carries,
// queues its identity event alone and stamps nothing else: the reference graph keeps no history,
// no record gives an ask's parts at a cut (reason P, leaveOutAskParts), and a past-time answer
// leaves out the count and the parts (askFieldsAtTheCut, eventPageAtTheCut).
func queueAskDetails(ctx context.Context, b *pgx.Batch, who model.Actor, asks []*model.Ask) func() error {
	apply := queueAskDetailsByID(ctx, b, who, distinctAskIDs(asks))
	return func() error { return apply(asks) }
}

// queueAskDetailsByID is queueAskDetails for a read that knows its asks' ids before it holds
// their rows, so it queues their details beside the statement that reads the rows; the apply
// takes the rows once the batch is closed.
func queueAskDetailsByID(ctx context.Context, b *pgx.Batch, who model.Actor, askIDs []string) func([]*model.Ask) error {
	openedEventIDs := make(map[string]int64, len(askIDs))
	events.QueueOpenedEventIDs(ctx, b, askIDs, openedEventIDs)
	applyFields := queueAskCountsAndParts(ctx, b, who, askIDs)
	return func(asks []*model.Ask) error {
		if err := applyOpenedEventIDs(asks, openedEventIDs); err != nil {
			return err
		}
		return applyFields(asks)
	}
}

// queueAskCountsAndParts queues in b the inbound graph-edge count of each listed ask and the part
// ids of its options and of its answer with its part revision, the details beside its identity
// event, which the single-ask read takes from its row's own statement (askRowStatement). A read
// at a cut queues neither and its apply stamps nothing (queueAskDetails).
func queueAskCountsAndParts(ctx context.Context, b *pgx.Batch, who model.Actor, askIDs []string) func([]*model.Ask) error {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return func([]*model.Ask) error { return nil }
	}
	counts := map[string]int{}
	countsErr := refs.QueueAskBacklinkCounts(ctx, b, who, askIDs, counts)
	applyParts := refs.QueueAskPartRows(b, askIDs)
	return func(asks []*model.Ask) error {
		if countsErr != nil {
			return countsErr
		}
		applyAskBacklinkCounts(asks, counts)
		partIDs := make([]refs.AskIDs, len(asks))
		applyParts(asks, partIDs)
		applyAskPartIDs(asks, partIDs)
		return nil
	}
}

// queueAskListDetails queues every read of a list of asks a person is shown that is keyed by the
// list's ask ids, so a page selection can supply those ids before the ask rows themselves are
// read: the details (queueAskDetailsByID), each ask's rewrite at the present, as
// queueAskReadDetails reads it, the threads where the list carries them, and what the list
// leaves out at a cut.
func queueAskListDetails(ctx context.Context, b *pgx.Batch, who model.Actor, ids []string, threads *listedAskThreadRows, trees bool) func([]*model.Ask) error {
	details := queueAskDetailsByID(ctx, b, who, ids)
	_, atCut := asof.CutFrom(ctx)
	rewrites := map[string]model.TextRewrite{}
	if !atCut {
		queueAskRewrites(b, ids, rewrites)
	}
	if threads != nil {
		queueListedAskThreads(ctx, b, ids, threads)
	}
	applyCut := queueListedAsksAtTheCut(ctx, b, ids, trees)
	return func(asks []*model.Ask) error {
		if err := details(asks); err != nil {
			return err
		}
		applyAskRewrites(asks, rewrites)
		applyCut(asks)
		return nil
	}
}

// readAskListDetails reads queueAskListDetails's stage for asks and, where threads is given, the
// threads' second stage (completeListedAskThreads): on tx where it is given, so they stand in the
// snapshot the asks were read in, and on the pool where it is nil.
func (s *server) readAskListDetails(ctx context.Context, tx pgx.Tx, who model.Actor, asks []*model.Ask, threads *listedAskThreadRows, trees bool) error {
	if len(asks) == 0 {
		return nil
	}
	ids := distinctAskIDs(asks)
	var b pgx.Batch
	apply := queueAskListDetails(ctx, &b, who, ids, threads, trees)
	if err := s.sendStage(ctx, tx, &b).Close(); err != nil {
		return err
	}
	if err := apply(asks); err != nil {
		return err
	}
	if threads != nil {
		return s.completeListedAskThreads(ctx, tx, who, ids, threads, trees)
	}
	return nil
}

func (s *server) sendStage(ctx context.Context, tx pgx.Tx, b *pgx.Batch) pgx.BatchResults {
	if tx != nil {
		return s.deps.Store.Pool.SendTxBatchInOneTrip(ctx, tx, b)
	}
	return s.deps.Store.Pool.SendBatchInOneTrip(ctx, b)
}

// queueAskReadDetails is queueAskDetails for a read of asks a person is shown - an owner's asks,
// the issue read's open asks - which carries each ask's rewrite too (text_rewrites.go). An event
// payload's asks carry no rewrite, so their read queues none. A read at a cut queues no rewrite
// either: ask_rewrites keeps only each ask's newest run and whether it still runs is a read of
// now, so a past-time answer leaves the rewrite out (askFieldsAtTheCut).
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
// owner's asks.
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

// applyAskPartIDs stamps each ask with the ids read for it over `ask_blocks`
// (refs.QueueAskPartRows), in the asks' own order: the part id of each of its options and of its
// answer, and the revision its parts have reached, so every read that shows an ask's options
// shows the reference of each: `dispatch://<key>/ask/<id>#b-<part id>`, pinned to the ask's
// `revision` with `@v<N>`. A write reads none, since its answer carries no id. The read of one
// ask and a list read's batch both end here (queueAskCountsAndParts).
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
