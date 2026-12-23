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
)

func askWaitingOn(ctx context.Context, q queryer, askID string) (string, error) {
	var waitingOn string
	if err := q.QueryRow(ctx, `select `+inboxsql.WaitingOnExpression+`
		from asks a`+inboxsql.LastReplyJoin+`
		where a.id = $1 and a.state = 'open'`, askID).Scan(&waitingOn); err != nil {
		return "", fmt.Errorf("read ask waiting_on: %w", err)
	}
	return waitingOn, nil
}

func askWaitingOnPerson(ctx context.Context, q queryer, owner owner, askedOf *string) (string, error) {
	var person string
	if err := q.QueryRow(ctx, `select `+inboxsql.AskedOfPersonExpression+`
		from (select $1::text as asked_of, $2::text as issue_key, $3::uuid as artifact_id) a`+inboxsql.AskedOfPersonJoins,
		askedOf, owner.IssueKey, owner.ArtifactID).Scan(&person); err != nil {
		return "", fmt.Errorf("read ask waiting_on_person: %w", err)
	}
	return person, nil
}

func askSearchTextOf(ask string) string {
	return ask + `.question || ' ' || ask_search_suffix(` + ask + `.options, ` + asks.NodeAnswerJSONOf(ask) + `)`
}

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
	left join lateral (select project_key, slug, name, is_primary from artifacts where id = ` + inboxsql.AskAnchorArtifactID + ` limit 1) aa on true
	left join lateral (select project_key, slug, name, is_primary from artifacts where id = (a.approval->>'artifact_id')::uuid limit 1) pa on true
	left join lateral (select key, project_key, assignee from issues i where i.key = a.issue_key limit 1) i on true
	left join lateral (select project_key from artifacts ar where ar.id = a.artifact_id limit 1) ar on true
	left join lateral (select default_assignee from projects p where p.key = ` + inboxsql.AskOwnerProject + ` limit 1) p on true
	` + inboxsql.LastReplyJoin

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

func applyAskBacklinkCounts(asks []*model.Ask, counts map[string]int) {
	for _, ask := range asks {
		count := counts[ask.ID]
		ask.ReferencedByCount = &count
	}
}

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

func loadAskDetails(ctx context.Context, q queryer, who model.Actor, asks []*model.Ask) error {
	return sendAskDetails(ctx, q, who, asks, queueAskDetails)
}

func loadAskReadDetails(ctx context.Context, q queryer, who model.Actor, asks []*model.Ask) error {
	return sendAskDetails(ctx, q, who, asks, queueAskReadDetails)
}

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
