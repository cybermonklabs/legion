package api

import (
	"context"
	"encoding/json"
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

var treeReadingsSQL = `
	select placed.to_kind, placed.to_id, reading.id, reading.made_at, reading.state, author.to_kind, author.to_id,
		reading_block.artifact_id::text, reading_block.block_id,
		(select held.text from document_block_history held
			where held.artifact_id = reading_block.artifact_id and held.block_id = reading_block.block_id
			order by held.version desc limit 1),
		(select max(version.number) from artifact_versions version where version.artifact_id = reading_block.artifact_id)
	from (
		` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id, t.from_id`, `t.to_kind, t.to_id, t.from_id, t.asserted`,
	`(t.to_kind, t.to_id) in (select asked.kind, asked.id from unnest($1::text[], $2::text[]) asked (kind, id))
			and t.kind = '`+graphstore.TuplePartOf+`' and t.from_kind = '`+refs.BlockNodeKind+`' and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) placed
	join graph_nodes reading on reading.kind = '` + refs.BlockNodeKind + `' and reading.id = placed.from_id
	left join document_blocks reading_block on reading_block.node_kind = reading.kind and reading_block.node_address = reading.id
	left join lateral (
		` + refs.CurrentFarEndSQL(`reading.kind`, `reading.id`, graphstore.TupleAuthoredBy) + `
	) author on true
	where placed.asserted and reading.supertag = '` + refs.ReadingSupertag + `'
		and reading.state <> '` + graphstore.StateGone + `' and ` + refs.VisibleRow("reading", "$3") + `
		and not exists (select 1 from artifacts reading_document
			join artifact_deletions reading_deletion on reading_deletion.artifact_id = reading_document.id
			where reading_document.ref_key = split_part(reading.id, '#', 1) and reading_deletion.deleted_at is not null)
	order by placed.to_kind, placed.to_id, reading.made_at, reading.id`

type treeReasoning struct {
	lenses   map[refs.Target][]displaymodel.LensRead
	readings map[refs.Target][]displaymodel.IssueTreeReading
	drawn    map[string]drawnReading
}

type drawnReading struct {
	markdown string
	source   core.BlockTreeSource
}

type heldReading struct {
	on        refs.Target
	id        string
	createdAt time.Time
	state     string
	author    *displaymodel.ReasoningAuthor
	block     *refs.DocumentBlock
	version   int
	text      string
}

func readTreeReasoning(ctx context.Context, tx pgx.Tx, who model.Actor, lensOn map[refs.Target]string, readingOn []refs.Target, trees bool) (treeReasoning, error) {
	var reasoning treeReasoning
	var err error
	if reasoning.lenses, err = graph.LensesOnNodes(ctx, tx, who, lensOn); err != nil {
		return treeReasoning{}, err
	}
	held, err := treeReadings(ctx, tx, who, readingOn)
	if err != nil {
		return treeReasoning{}, err
	}
	if reasoning.drawn, err = drawnReadings(ctx, tx, held, trees); err != nil {
		return treeReasoning{}, err
	}
	for _, reading := range held {
		if drawn, found := reasoning.drawn[reading.id]; found {
			reading.text = drawn.markdown
		}
		if reasoning.readings == nil {
			reasoning.readings = map[refs.Target][]displaymodel.IssueTreeReading{}
		}
		reasoning.readings[reading.on] = append(reasoning.readings[reading.on], displaymodel.IssueTreeReading{
			Address: reading.id, Text: reading.text, Author: reading.author, CreatedAt: reading.createdAt, State: reading.state,
		})
	}
	return reasoning, nil
}

func (reasoning treeReasoning) empty() bool {
	return len(reasoning.lenses) == 0 && len(reasoning.readings) == 0
}

func (reasoning treeReasoning) attach(node *displaymodel.IssueTreeNode) {
	target := refs.Target{Kind: node.Kind, ID: node.ID}
	node.Lenses, node.Readings = reasoning.lenses[target], reasoning.readings[target]
}

func (reasoning treeReasoning) shape(reader *texttrees.Reader) {
	for _, lenses := range reasoning.lenses {
		graph.ShapeLenses(reader, lenses)
	}
	for _, readings := range reasoning.readings {
		for at := range readings {
			reading := &readings[at]
			if drawn, held := reasoning.drawn[reading.Address]; held {
				core.RegisterBlockTree(reader, pmdoc.DisplayLatest, &reading.TextTree, drawn.markdown, drawn.source)
			}
		}
	}
}

func issueLensPage(lenses []displaymodel.LensRead, start, budget int) ([]displaymodel.LensRead, int, error) {
	if start >= len(lenses) {
		return nil, 0, nil
	}
	end, used := start, 0
	for ; end < len(lenses); end++ {
		encoded, err := json.Marshal(lenses[end])
		if err != nil {
			return nil, 0, err
		}
		if end > start && used+len(encoded)+1 > budget {
			break
		}
		used += len(encoded) + 1
	}
	if end == len(lenses) {
		return lenses[start:end], 0, nil
	}
	return lenses[start:end], end, nil
}

func (s *server) addConversationReasoning(r *http.Request, tx pgx.Tx, key string, page issuetree.ConversationPage, issueLenses bool) (treeReasoning, error) {
	ctx := r.Context()
	on := map[refs.Target]string{}
	if issueLenses {
		on[refs.Target{Kind: graphstore.KindIssue, ID: key}] = issuetree.ConversationAddress(key, graphstore.KindIssue, key)
	}
	var answered []refs.Target
	for index, node := range page.Nodes {
		if address := conversationNodeAddress(key, node.Kind, node.ID); page.Lensed[index] && address != "" {
			on[refs.Target{Kind: node.Kind, ID: node.ID}] = address
		}
		if page.Readings[index] && node.Kind == graphstore.KindAsk && node.Answer != nil {
			answered = append(answered, refs.Target{Kind: node.Kind, ID: node.ID})
		}
	}
	if len(on) == 0 && len(answered) == 0 {
		return treeReasoning{}, nil
	}
	actor, _, _ := core.AdmittedCallerOf(r)
	who, err := s.GraphReader(ctx, actor)
	if err != nil {
		return treeReasoning{}, err
	}
	reasoning, err := readTreeReasoning(ctx, tx, who, on, answered, texttrees.Wanted(r))
	if err != nil {
		return treeReasoning{}, err
	}
	for index := range page.Nodes {
		reasoning.attach(&page.Nodes[index])
	}
	return reasoning, nil
}

func conversationNodeAddress(key, kind, id string) string {
	if kind == graphstore.KindConstraint {
		return refs.StoreRef(kind, id)
	}
	return issuetree.ConversationAddress(key, kind, id)
}

func treeReadings(ctx context.Context, tx pgx.Tx, who model.Actor, on []refs.Target) ([]heldReading, error) {
	if len(on) == 0 {
		return nil, nil
	}
	kinds, ids := make([]string, len(on)), make([]string, len(on))
	for index, target := range on {
		kinds[index], ids[index] = target.Kind, target.ID
	}
	rows, err := tx.Query(ctx, treeReadingsSQL, kinds, ids, refs.VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("read the readings of the answered asks and the decisions: %w", err)
	}
	var held []heldReading
	var targets []refs.Target
	for rows.Next() {
		var reading heldReading
		var authorKind, authorID, artifactID, blockID, text *string
		var version *int
		if err := rows.Scan(&reading.on.Kind, &reading.on.ID, &reading.id, &reading.createdAt, &reading.state, &authorKind, &authorID,
			&artifactID, &blockID, &text, &version); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan a reading of an answered ask or a decision: %w", err)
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
		return nil, fmt.Errorf("read the readings of the answered asks and the decisions: %w", err)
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
