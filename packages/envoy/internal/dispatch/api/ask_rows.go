package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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
// and the two functions that call it (openAskPrepared in api/asks.go, requestApproval in
// api/reviews.go) already hold the ask they wrote. A route whose answer is a full ask read back -
// the hand-on's - reads it through loadAsk instead.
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
// in two cases: where a process of the release before wrote the row alone, and on an ask its node
// holds resolved, whose row keeps the answer it held, which no read shows. A query can match such
// words, and the hit then shows the question and the options without them; the vector ranks and
// shows no answer, and moving it onto the node would take a trigger over graph_tuples and a
// rewrite of every ask's vector, a migration of its own.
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
// query answered: attachAskReadFields for one ask, attachAskBacklinkCounts for the Decisions
// page's asks, countAskBacklinksInSlices for the Inbox's, and queueAskDetails for every other
// list of asks.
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
	return queueAskDetailsCounted(ctx, b, who, asks, true)
}

// queueAskDetailsCounted is queueAskDetails with the asks' counts queued in b where counted is
// set, and left to the caller where it is not: the Inbox counts its asks apart from its batch
// (countAskBacklinksInSlices).
func queueAskDetailsCounted(ctx context.Context, b *pgx.Batch, who model.Actor, asks []*model.Ask, counted bool) func() error {
	askIDs := distinctAskIDs(asks)
	openedEventIDs := make(map[string]int64, len(askIDs))
	events.QueueOpenedEventIDs(ctx, b, askIDs, openedEventIDs)
	if _, atCut := asof.CutFrom(ctx); atCut {
		return func() error { return applyOpenedEventIDs(asks, openedEventIDs) }
	}
	applyCountsAndParts, countsErr := queueAskCountsAndParts(ctx, b, who, asks, askIDs, counted)
	return func() error {
		if countsErr != nil {
			return countsErr
		}
		if err := applyOpenedEventIDs(asks, openedEventIDs); err != nil {
			return err
		}
		applyCountsAndParts()
		return nil
	}
}

// queueAskCountsAndParts queues in b each ask's inbound graph-edge count, where counted is set,
// and then the part ids of its options and of its answer with its part revision, and returns the
// apply that stamps both once the batch is closed, with the count's refusal: the read of one ask
// (attachAskReadFields) and a list's batch (queueAskDetailsCounted) both queue them here. A
// refused count queues nothing of its own, and the part ids are queued all the same.
func queueAskCountsAndParts(ctx context.Context, b *pgx.Batch, who model.Actor, asks []*model.Ask, askIDs []string, counted bool) (func(), error) {
	counts := map[string]int{}
	partIDs := make([]refs.AskIDs, len(asks))
	var err error
	if counted {
		err = refs.QueueAskBacklinkCounts(ctx, b, who, askIDs, counts)
	}
	refs.QueueAskPartIDs(b, asks, partIDs)
	return func() {
		if counted {
			applyAskBacklinkCounts(asks, counts)
		}
		applyAskPartIDs(asks, partIDs)
	}, err
}

// inboxCountSlice is how many asks one statement of the Inbox's counts counts at most
// (countAskBacklinksInSlices). Five keeps a statement short when the index is cold: the five
// most-cited asks of an Inbox read about 900 blocks, under 1 s at the 0.687 ms per block read
// Cloud SQL took in production, where twenty read about 2,700, 1.9 s. A statement's reads follow the
// citations of the asks it counts, so the slice holds each one to five asks' worth, well within the
// 5 s a transaction keeps, however large an Inbox grows. A smaller slice costs a cold request
// little, since it reads the same blocks in all, in more statements.
var inboxCountSlice = 5

// inboxCountPlanMode is the first statement of each slice's transaction: it plans the slice's count
// with the generic plan its prepared statement keeps (set_config's is_local ends it with the
// slice's transaction). PostgreSQL costs the generic plan of a five-ask slice above a custom one,
// so it planned each slice afresh, about 3.3 ms a slice and 0.66 s for an Inbox of 998 asks.
const inboxCountPlanMode = `select set_config('plan_cache_mode', 'force_generic_plan', true)`

// countAskBacklinksInSlices stamps each of asks with its count (applyAskBacklinkCounts), read by
// refs.QueueAskBacklinkCounts in statements of at most size asks each, each in a batch of its own
// after inboxCountPlanMode, so each is its own transaction. One statement over every ask of the
// Inbox is one transaction whose reads grow with the asks, and held its snapshot for 45 s cold
// under load; a slice holds its snapshot for one slice's reads. Each slice reads its own snapshot,
// so two slices' counts can be from moments a few seconds apart, which a display count can be. A
// read at a cut counts nothing, as queueAskDetails does.
func countAskBacklinksInSlices(ctx context.Context, q queryer, who model.Actor, asks []*model.Ask, size int) error {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return nil
	}
	askIDs := distinctAskIDs(asks)
	counts := make(map[string]int, len(askIDs))
	for slice := range slices.Chunk(askIDs, size) {
		batch := &pgx.Batch{}
		store.QueueExec(batch, "plan the Inbox's count slice generically", inboxCountPlanMode)
		if err := refs.QueueAskBacklinkCounts(ctx, batch, who, slice, counts); err != nil {
			return err
		}
		if err := q.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
	}
	applyAskBacklinkCounts(asks, counts)
	return nil
}

// queueAskReadDetails is queueAskDetails for a read of asks a person is shown - the Inbox's rows,
// an owner's asks, the issue read's open asks, the /api/v2 ask reads - which carries each ask's
// rewrite too (text_rewrites.go). An event payload's asks carry no rewrite, so their read queues
// none. A read at a cut queues no rewrite either: ask_rewrites keeps only each ask's newest run
// and whether it still runs is a read of now, so a past-time answer leaves the rewrite out
// (askFieldsAtTheCut).
func queueAskReadDetails(ctx context.Context, b *pgx.Batch, who model.Actor, asks []*model.Ask) func() error {
	return queueAskReadDetailsCounted(ctx, b, who, asks, true)
}

// queueAskReadDetailsCounted is queueAskReadDetails with the counts queued where counted is set
// (queueAskDetailsCounted).
func queueAskReadDetailsCounted(ctx context.Context, b *pgx.Batch, who model.Actor, asks []*model.Ask, counted bool) func() error {
	apply := queueAskDetailsCounted(ctx, b, who, asks, counted)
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
// owner's asks, the Inbox's rows and the /api/v2 ask reads.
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
// (refs.QueueAskPartIDs), in the asks' own order: the part id of each of its options and of its
// answer, and the revision its parts have reached, so every read that shows an ask's options
// shows the reference of each: `dispatch://<key>/ask/<id>#b-<part id>`, pinned to the ask's
// `revision` with `@v<N>`. A write reads none, since its answer carries no id. The read of one
// ask (attachAskReadFields) and a list read's batch (queueAskDetails) both end here.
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

// attachAskReadFields is what the read of one ask (getAsk) attaches beyond its row, in one batch:
// its inbound graph-edge count and the part ids of its options and of its answer with its part
// revision. A write attaches none. That read takes the ask's rewrite from the statement that reads
// its edits (loadAskEditsAndRewrite). A list of asks reads the same fields and the rewrite, with
// their identity events, in one batch instead (queueAskReadDetails, loadAskReadDetails). A read at
// a cut reads none of them, as queueAskReadDetails reads none.
//
// The count unions every arm that can point at an ask, so planning it costs several times running
// it, and PostgreSQL plans a prepared statement afresh for each of a connection's first five runs.
// refs holds the count's generic plan and its custom one to the same bound of buffers read, for
// six asks cited at most three times each under statistics taken before the store held any block
// (backlink_count_statement_test.go), so the batch takes the generic plan from the first run, for
// the batch's own implicit transaction alone (queueLocalSetting).
func attachAskReadFields(ctx context.Context, q queryer, who model.Actor, asks []*model.Ask) error {
	if _, atCut := asof.CutFrom(ctx); atCut || len(asks) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	queueLocalSetting(batch, "plan_cache_mode", "force_generic_plan")
	apply, err := queueAskCountsAndParts(ctx, batch, who, asks, distinctAskIDs(asks), true)
	if err != nil {
		return err
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	apply()
	return nil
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
