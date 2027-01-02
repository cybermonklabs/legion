package api

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var conversationReadingsSQL = `
	select placed.to_id, reading.id, reading.made_at, reading.state, author.to_kind, author.to_id,
		reading_block.artifact_id::text, reading_block.block_id,
		(select held.text from document_block_history held
			where held.artifact_id = reading_block.artifact_id and held.block_id = reading_block.block_id
			order by held.version desc limit 1),
		(select max(version.number) from artifact_versions version where version.artifact_id = reading_block.artifact_id)
	from (
		` + graphstore.CurrentTupleRead(`t.to_id, t.from_id`, `t.to_id, t.from_id, t.asserted`,
	`t.to_kind = '`+graphstore.KindAsk+`' and t.to_id = any($1) and t.kind = '`+graphstore.TuplePartOf+`'
			and t.from_kind = '`+refs.BlockNodeKind+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) placed
	join graph_nodes reading on reading.kind = '` + refs.BlockNodeKind + `' and reading.id = placed.from_id
	left join document_blocks reading_block on reading_block.node_kind = reading.kind and reading_block.node_address = reading.id
	left join lateral (
		` + refs.CurrentFarEndSQL(`reading.kind`, `reading.id`, graphstore.TupleAuthoredBy) + `
	) author on true
	where placed.asserted and reading.supertag = '` + refs.ReadingSupertag + `'
		and reading.state <> '` + graphstore.StateGone + `' and ` + refs.VisibleRow("reading", "$2") + `
		and not exists (select 1 from artifacts reading_document
			join artifact_deletions reading_deletion on reading_deletion.artifact_id = reading_document.id
			where reading_document.ref_key = split_part(reading.id, '#', 1) and reading_deletion.deleted_at is not null)
	order by placed.to_id, reading.made_at, reading.id`

type conversationReasoning struct {
	issueLenses []displaymodel.LensRead
	drawn       map[string]drawnReading
}

type drawnReading struct {
	markdown string
	source   core.BlockTreeSource
}

type heldReading struct {
	ask, id   string
	createdAt time.Time
	state     string
	author    *displaymodel.ReasoningAuthor
	block     *refs.DocumentBlock
	version   int
	text      string
}

func (s *server) addConversationReasoning(r *http.Request, tx pgx.Tx, key string, nodes []displaymodel.IssueTreeNode, first bool) (conversationReasoning, error) {
	ctx := r.Context()
	actor, _, _ := core.AdmittedCallerOf(r)
	who, err := s.GraphReader(ctx, actor)
	if err != nil {
		return conversationReasoning{}, err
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
		return conversationReasoning{}, err
	}
	held, err := conversationReadings(ctx, tx, who, answered)
	if err != nil {
		return conversationReasoning{}, err
	}
	reasoning := conversationReasoning{issueLenses: lenses[issue]}
	if reasoning.drawn, err = drawnReadings(ctx, tx, held, texttrees.Wanted(r)); err != nil {
		return conversationReasoning{}, err
	}
	readings := map[string][]displaymodel.IssueTreeReading{}
	for _, reading := range held {
		if drawn, found := reasoning.drawn[reading.id]; found {
			reading.text = drawn.markdown
		}
		readings[reading.ask] = append(readings[reading.ask], displaymodel.IssueTreeReading{
			Address: reading.id, Text: reading.text, Author: reading.author, CreatedAt: reading.createdAt, State: reading.state,
		})
	}
	for index := range nodes {
		node := &nodes[index]
		node.Lenses = lenses[refs.Target{Kind: node.Kind, ID: node.ID}]
		if node.Kind == graphstore.KindAsk && node.Answer != nil {
			node.Readings = readings[node.ID]
		}
	}
	return reasoning, nil
}

func conversationNodeAddress(key, kind, id string) string {
	if kind == graphstore.KindConstraint {
		return refs.StoreRef(kind, id)
	}
	return issuetree.ConversationAddress(key, kind, id)
}

func conversationReadings(ctx context.Context, tx pgx.Tx, who model.Actor, asks []string) ([]heldReading, error) {
	if len(asks) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, conversationReadingsSQL, asks, refs.VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("read the readings of the answered asks: %w", err)
	}
	var held []heldReading
	var targets []refs.Target
	for rows.Next() {
		var reading heldReading
		var authorKind, authorID, artifactID, blockID, text *string
		var version *int
		if err := rows.Scan(&reading.ask, &reading.id, &reading.createdAt, &reading.state, &authorKind, &authorID,
			&artifactID, &blockID, &text, &version); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan a reading of an answered ask: %w", err)
		}
		if authorKind != nil && authorID != nil {
			reading.author = &displaymodel.ReasoningAuthor{Kind: *authorKind, ID: *authorID}
		}
		if artifactID != nil && blockID != nil && text != nil && version != nil {
			reading.block, reading.text, reading.version = &refs.DocumentBlock{ArtifactID: *artifactID, BlockID: *blockID}, *text, *version
		}
		reading.createdAt = reading.createdAt.UTC()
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
	shown := held[:0]
	for _, reading := range held {
		node, found := resolved[refs.Target{Kind: refs.BlockNodeKind, ID: reading.id}]
		if !found || node.Ref == "" {
			continue
		}
		reading.id = node.Ref
		shown = append(shown, reading)
	}
	return shown, nil
}

func drawnReadings(ctx context.Context, tx pgx.Tx, held []heldReading, trees bool) (map[string]drawnReading, error) {
	var placing []heldReading
	var blocks, multiline []refs.DocumentBlock
	var wholes []string
	for _, reading := range held {
		if reading.block == nil {
			continue
		}
		placing = append(placing, reading)
		blocks = append(blocks, *reading.block)
		wholes = append(wholes, reading.text)
		if strings.Contains(reading.text, "\n") {
			multiline = append(multiline, *reading.block)
		}
	}
	if len(placing) == 0 {
		return nil, nil
	}
	outermost, err := refs.OutermostContainers(ctx, tx, multiline)
	if err != nil {
		return nil, err
	}
	left := graphkit.PlacementWorkMax
	placements := graphkit.ContainerPlacements(outermost, blocks, wholes, &left)
	prefixes := make(map[string]string, len(placing))
	sources := map[string]core.BlockTreeSource{}
	type storedVersion struct {
		artifactID string
		version    int
	}
	documents := map[storedVersion][]int{}
	var order []storedVersion
	for at, reading := range placing {
		placement := placements[at]
		prefixes[reading.id] = placement.Prefix
		if placement.Ambiguous || placement.Unplaced || trees && strings.Contains(reading.text, "[^") {
			document := storedVersion{artifactID: reading.block.ArtifactID, version: reading.version}
			if _, seen := documents[document]; !seen {
				order = append(order, document)
			}
			documents[document] = append(documents[document], at)
		}
	}
	for _, document := range order {
		texts := map[string]graphkit.DrawnText{}
		ranged := false
		for _, at := range documents[document] {
			placement := placements[at]
			texts[placing[at].id] = graphkit.DrawnText{Block: blocks[at], Text: wholes[at], Ambiguous: placement.Ambiguous, Unplaced: placement.Unplaced}
			ranged = ranged || placement.Ambiguous || placement.Unplaced
		}
		stored, err := core.DocumentVersionIn(ctx, tx, document.artifactID, document.version)
		if err == nil {
			var called map[string]core.BlockTreeSource
			var placed map[string]string
			if called, placed, err = graphkit.DocumentFootnoteContext(ctx, stored, texts, ranged); err == nil {
				for address, source := range called {
					if strings.Contains(texts[address].Text, "[^") {
						sources[address] = source
					}
				}
				maps.Copy(prefixes, placed)
				continue
			}
		}
		if ended := ctx.Err(); ended != nil {
			return nil, ended
		}
		slog.Warn("dispatch: read a document's footnote definitions and nested blocks for its readings' trees",
			"artifact", document.artifactID, "version", document.version, "error", docs.LoggedError(err))
	}
	drawn := make(map[string]drawnReading, len(placing))
	for at, reading := range placing {
		source := sources[reading.id]
		source.Piece = true
		drawn[reading.id] = drawnReading{markdown: refs.ReadingWords(core.WithoutPrefix(wholes[at], prefixes[reading.id])), source: source}
	}
	return drawn, nil
}

func shapeConversationReasoning(reader *texttrees.Reader, nodes []displaymodel.IssueTreeNode, reasoning conversationReasoning) {
	graph.ShapeLenses(reader, reasoning.issueLenses)
	for index := range nodes {
		node := &nodes[index]
		graph.ShapeLenses(reader, node.Lenses)
		for at := range node.Readings {
			reading := &node.Readings[at]
			if drawn, held := reasoning.drawn[reading.Address]; held {
				core.RegisterBlockTree(reader, pmdoc.DisplayLatest, &reading.TextTree, drawn.markdown, drawn.source)
			}
		}
	}
}
