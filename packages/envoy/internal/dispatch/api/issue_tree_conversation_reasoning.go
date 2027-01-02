package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var conversationReadingsSQL = `
	select placed.to_id, reading.id, reading.made_at, reading.state, author.to_kind, author.to_id
	from (
		` + graphstore.CurrentTupleRead(`t.to_id, t.from_id`, `t.to_id, t.from_id, t.asserted`,
	`t.to_kind = '`+graphstore.KindAsk+`' and t.to_id = any($1) and t.kind = '`+graphstore.TuplePartOf+`'
			and t.from_kind = '`+refs.BlockNodeKind+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) placed
	join graph_nodes reading on reading.kind = '` + refs.BlockNodeKind + `' and reading.id = placed.from_id
	left join lateral (
		` + refs.CurrentFarEndSQL(`reading.kind`, `reading.id`, graphstore.TupleAuthoredBy) + `
	) author on true
	where placed.asserted and reading.supertag = '` + refs.ReadingSupertag + `'
		and reading.state <> '` + graphstore.StateGone + `' and ` + refs.VisibleRow("reading", "$2") + `
		and not exists (select 1 from artifacts reading_document
			join artifact_deletions reading_deletion on reading_deletion.artifact_id = reading_document.id
			where reading_document.ref_key = split_part(reading.id, '#', 1) and reading_deletion.deleted_at is not null)
	order by placed.to_id, reading.made_at, reading.id`

func (s *server) addConversationReasoning(r *http.Request, tx pgx.Tx, key string, nodes []displaymodel.IssueTreeNode, first bool) ([]displaymodel.LensRead, error) {
	ctx := r.Context()
	actor, _, _ := core.AdmittedCallerOf(r)
	who, err := s.GraphReader(ctx, actor)
	if err != nil {
		return nil, err
	}
	issue := refs.Target{Kind: graphstore.KindIssue, ID: key}
	on := make(map[refs.Target]string, len(nodes)+1)
	if first {
		on[issue] = issuetree.ConversationAddress(key, graphstore.KindIssue, key)
	}
	var answered []string
	for _, node := range nodes {
		if address := conversationNodeAddress(key, node.Kind, node.ID); address != "" {
			on[refs.Target{Kind: node.Kind, ID: node.ID}] = address
		}
		if node.Kind == graphstore.KindAsk && node.Answer != nil {
			answered = append(answered, node.ID)
		}
	}
	lenses, err := graph.LensesOnNodes(ctx, tx, who, on)
	if err != nil {
		return nil, err
	}
	readings, err := conversationReadings(ctx, tx, who, answered)
	if err != nil {
		return nil, err
	}
	for index := range nodes {
		node := &nodes[index]
		node.Lenses = lenses[refs.Target{Kind: node.Kind, ID: node.ID}]
		if node.Kind == graphstore.KindAsk && node.Answer != nil {
			node.Readings = readings[node.ID]
		}
	}
	return lenses[issue], nil
}

func conversationNodeAddress(key, kind, id string) string {
	if kind == graphstore.KindConstraint {
		return refs.StoreRef(kind, id)
	}
	return issuetree.ConversationAddress(key, kind, id)
}

func conversationReadings(ctx context.Context, tx pgx.Tx, who model.Actor, asks []string) (map[string][]displaymodel.IssueTreeReading, error) {
	if len(asks) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, conversationReadingsSQL, asks, refs.VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("read the readings of the answered asks: %w", err)
	}
	type heldReading struct {
		ask, id   string
		createdAt time.Time
		state     string
		author    *displaymodel.ReasoningAuthor
	}
	var held []heldReading
	var targets []refs.Target
	for rows.Next() {
		var reading heldReading
		var authorKind, authorID *string
		if err := rows.Scan(&reading.ask, &reading.id, &reading.createdAt, &reading.state, &authorKind, &authorID); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan a reading of an answered ask: %w", err)
		}
		if authorKind != nil && authorID != nil {
			reading.author = &displaymodel.ReasoningAuthor{Kind: *authorKind, ID: *authorID}
		}
		held = append(held, reading)
		targets = append(targets, refs.Target{Kind: refs.BlockNodeKind, ID: reading.id})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the readings of the answered asks: %w", err)
	}
	if len(held) == 0 {
		return nil, nil
	}
	resolved, err := refs.Nodes(ctx, tx, who, targets)
	if err != nil {
		return nil, err
	}
	readings := map[string][]displaymodel.IssueTreeReading{}
	for _, reading := range held {
		node, found := resolved[refs.Target{Kind: refs.BlockNodeKind, ID: reading.id}]
		if !found || node.Ref == "" {
			continue
		}
		readings[reading.ask] = append(readings[reading.ask], displaymodel.IssueTreeReading{
			Address: node.Ref, Text: node.Text, Author: reading.author, CreatedAt: reading.createdAt.UTC(), State: reading.state,
		})
	}
	return readings, nil
}

func shapeConversationReasoning(reader *texttrees.Reader, nodes []displaymodel.IssueTreeNode, lenses []displaymodel.LensRead) {
	graph.ShapeLenses(reader, lenses)
	for index := range nodes {
		node := &nodes[index]
		graph.ShapeLenses(reader, node.Lenses)
		for at := range node.Readings {
			reader.Text(&node.Readings[at].TextTree, node.Readings[at].Text)
		}
	}
}
