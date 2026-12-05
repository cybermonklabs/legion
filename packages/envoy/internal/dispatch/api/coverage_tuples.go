package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The coverage read and the results read answer over the store's tuples: each reads the issue's
// tree (docs.WalkIssueTree) and the serves tuples into its requirements, so a requirement or a
// check stands wherever the tree placed it, with no document's markdown walked.

// The words a check's newest standing result leaves it in (model.RequirementProof.Proves).
const (
	provesNone     = "none"
	provesFail     = "fail"
	provesReworded = "reworded"
	provesPass     = "pass"
)

// servingCheck is what the coverage read holds of one node that serves a requirement: its type,
// its issue, and its current text sum.
type servingCheck struct {
	typ, issue, sum string
}

// treeRequirements is what the coverage read reads of the requirement nodes of one issue's tree:
// the tree's cut; each requirement node the reader may see, in the tree's own order, with its id;
// the walk's parent of each node; the node of each requirement and of each node the walk names
// above one, as the reader may see it, and of each ask a question above one names; the ask whose
// node holds the question's state of each `:::ask` block above a requirement (questions); and each
// node of an issue above that a node of the walk's second part stands under that is closed in the
// tree of its own issue (above, closedAbove). These tell whether a requirement is closed.
type treeRequirements struct {
	cut       refs.TreeCut
	visible   []refs.Target
	ids       []string
	parents   map[refs.Target]refs.Target
	nodes     map[refs.Target]model.GraphNode
	questions map[refs.Target]refs.Target
	above     map[refs.Target]bool
}

// readTreeRequirements is the treeRequirements of tree for who. A requirement is closed by the
// state of each node the walk names on the climb from it, whatever its kind (closed): a block of a
// document; an ask, a comment or a message of the issue, or a block of one; a lens, a finding, a
// risk, a constraint or a document's node; and the issue's own node. Each ask, comment and message
// of the issue and each block of one comes from the walk's own read of the conversation
// (IssueTree.Conversation), which holds each as its loader answers it, its state among it, and
// leaves none out for any reader, since the store takes none of them reserved for its author
// (graphstore.AdmitAuthorOnly): they cost no read. Every other node of the walk on a climb, each
// requirement among them, is read for who (refs.Nodes), in one statement per kind, and a node who
// may not see is absent, as the tree read answers its child under the nearest node above that the
// reader may see. A question's state is its ask node's alone, never its `:::ask` block's
// (askHoldsState refuses a write on the block): an `:::ask` block above a requirement is read to
// its ask (questionAsks), in one statement sent only where a requirement stands under such a block,
// and that ask's node is the conversation's.
//
// A climb that leaves the walk ends at the node of an issue above that a node of the walk's second
// part stands under, which the walk does not take. That node and each node above it in the tree of
// its own issue, up to that issue's node, are read in one more statement, sent only where a
// requirement stands under such a node (closedAbove).
func readTreeRequirements(ctx context.Context, q queryer, who model.Actor, tree docs.IssueTree) (treeRequirements, error) {
	read := treeRequirements{cut: tree.Cut, parents: make(map[refs.Target]refs.Target, len(tree.Nodes))}
	var requirements []refs.Target
	askBlocks := map[refs.Target]bool{}
	for _, node := range tree.Nodes {
		target := refs.Target{Kind: node.Kind, ID: node.ID}
		read.parents[target] = node.Parent
		if node.Kind == refs.BlockNodeKind {
			switch node.Type {
			case requirementBlockType:
				requirements = append(requirements, target)
			case graphstore.SupertagAsk:
				askBlocks[target] = true
			}
		}
	}
	if len(requirements) == 0 {
		return read, nil
	}
	// Each node from a requirement up is climbed once: a climb stops at a node an earlier one
	// took, whose nodes above it that climb took too. forWho is each climbed node of the walk the
	// walk's conversation does not hold, and outside each climbed node the walk does not take.
	climbed := map[refs.Target]bool{}
	var forWho, outside []refs.Target
	for _, requirement := range requirements {
		for at := requirement; at != (refs.Target{}) && !climbed[at]; at = read.parents[at] {
			climbed[at] = true
			_, walked := read.parents[at]
			_, conversation := tree.Conversation[at]
			switch {
			case !walked:
				outside = append(outside, at)
			case !conversation:
				forWho = append(forWho, at)
			}
		}
	}
	nodes, err := refs.Nodes(ctx, q, who, forWho)
	if err != nil {
		return treeRequirements{}, err
	}
	for target := range climbed {
		if held, conversation := tree.Conversation[target]; conversation {
			nodes[target] = held.Node
		}
	}
	read.nodes = nodes
	if read.above, err = closedAbove(ctx, q, who, outside, read.cut); err != nil {
		return treeRequirements{}, err
	}
	// Each `:::ask` block leaves askBlocks once its id is queued, so questions names it once, and
	// a climb stops once no block is left to find.
	var questions []string
	for _, requirement := range requirements {
		if _, seen := nodes[requirement]; !seen {
			continue
		}
		read.visible = append(read.visible, requirement)
		read.ids = append(read.ids, requirement.ID)
		for at, steps := read.parents[requirement], 0; len(askBlocks) > 0 && at != (refs.Target{}) && steps <= len(read.parents); steps++ {
			if askBlocks[at] {
				questions = append(questions, at.ID)
				delete(askBlocks, at)
			}
			at = read.parents[at]
		}
	}
	if len(questions) == 0 {
		return read, nil
	}
	if read.questions, err = questionAsks(ctx, q, questions, read.cut); err != nil {
		return treeRequirements{}, err
	}
	for _, ask := range read.questions {
		if held, conversation := tree.Conversation[ask]; conversation {
			nodes[ask] = held.Node
		}
	}
	return read, nil
}

// questionAsksStatement is, at the cut whose seq bound $2 is, the ask of each `:::ask` block node
// $1 names, as refs' QuestionMap finds it off the tuples: the block's own ask, whose asked_on names
// the block, read into the block through graph_tuples_as_of_in, else, for a copy, its source, which
// the block's copied_from names, read out of it through graph_tuples_as_of_out. Of each relation
// the newest tuple at or below the bound is kept while it asserts. Each block's rows come own ask
// first, then newest first.
const questionAsksStatement = `
	select question.block, question.ask
	from (
		select newest.block, newest.ask, true as own, newest.seq
		from (
			select distinct on (t.to_id, t.from_id) t.to_id as block, t.from_id as ask, t.seq, t.asserted
			from graph_tuples t
			where t.to_kind = '` + refs.BlockNodeKind + `' and t.to_id = any($1) and t.kind = '` + graphstore.TupleAskedOn + `'
			  and t.from_kind = '` + graphstore.KindAsk + `' and t.seq <= $2
			order by t.to_id, t.from_id, t.seq desc
		) newest
		where newest.asserted
		union all
		select newest.block, newest.ask, false, newest.seq
		from (
			select distinct on (t.from_id, t.to_id) t.from_id as block, t.to_id as ask, t.seq, t.asserted
			from graph_tuples t
			where t.from_kind = '` + refs.BlockNodeKind + `' and t.from_id = any($1) and t.kind = '` + graphstore.TupleCopiedFrom + `'
			  and t.to_kind = '` + graphstore.KindAsk + `' and t.seq <= $2
			order by t.from_id, t.to_id, t.seq desc
		) newest
		where newest.asserted
	) question
	order by question.block, question.own desc, question.seq desc`

// questionAsks is the ask whose node holds the question's state of each of blocks, `:::ask` block
// nodes, at cut's seq, the head's where it is a dated cut (questionAsksStatement): the first row of
// each block. A copy whose node holds no copied_from yet, whose source only its opening line names,
// gets none, and its block reads by its own state: the walk keeps no block's opening line
// (refs.TreeChild holds the type it gives).
func questionAsks(ctx context.Context, q queryer, blocks []string, cut refs.TreeCut) (map[refs.Target]refs.Target, error) {
	seq, _ := treeCutBounds(cut)
	rows, err := q.Query(ctx, questionAsksStatement, blocks, seq)
	if err != nil {
		return nil, fmt.Errorf("read the asks of %d question blocks: %w", len(blocks), err)
	}
	defer rows.Close()
	questions := make(map[refs.Target]refs.Target, len(blocks))
	for rows.Next() {
		var block, ask string
		if err := rows.Scan(&block, &ask); err != nil {
			return nil, fmt.Errorf("read the ask of a question block: %w", err)
		}
		if target := (refs.Target{Kind: refs.BlockNodeKind, ID: block}); questions[target] == (refs.Target{}) {
			questions[target] = refs.Target{Kind: graphstore.KindAsk, ID: ask}
		}
	}
	return questions, rows.Err()
}

// aboveClimbDepth bounds the climb up the tree of an issue above (closedAboveStatement), as the
// block index bounds the climb up a block's chain (refs' authoredChainDepth): a tree is a few
// levels deep, and a chain a move closed into a loop ends there.
const aboveClimbDepth = 64

// closedAboveStatement is, of each start node $1 and $2 name, kind by kind and id by id - a node
// of an issue above that a node of a walk's second part stands under - whether it, or a node above
// it in the tree of its own issue, up to and with that issue's node, is overtaken as the reader
// whose credential $3 binds may see it (refs.VisibleNodeOfRow): a start it answers is closed. It
// climbs in one recursive statement, at most $4 nodes up, and a climb ends at the first node it
// finds overtaken, at an issue's node, and at a node with no parent.
//
// Each step takes the parent the walk of that node's own issue hangs it under (docs.WalkIssueTree):
// for a block of an ask, a comment or a message, which the store holds no row of, its item, which
// its id names (`<kind>/<uuid>#<block id>`, refs.ParseItemBlockNode), as the walk's read of the
// conversation places it; and for every other node where the tree hangs it (refs.TreeParentSQL): a
// conversation item by the columns of its row, and every other node, a block of a document, a lens,
// a finding, a risk, a constraint, a result, a document, by the far end of its current part_of, the
// one tuple a move writes (R7). A comment's part_of is its anchor's (R31), resolved as the walk
// resolves it (docs' anchorParent: the moved_to tuples and the room, refs.NamedBlockSQL).
//
// Tuples are read at or below the seq bound $5, the walk's cut; a state, as the walk's loaders and
// refs.Nodes read it, as it stands.
func closedAboveStatement() string {
	itemBlocks := `'` + refs.ItemAsk.BlockKind() + `', '` + refs.ItemComment.BlockKind() + `', '` + refs.ItemMessage.BlockKind() + `'`
	overtaken := func(kind, id string) string {
		return `coalesce((select held.state = '` + graphstore.StateOvertaken + `' and ` + refs.VisibleNodeOfRow(kind, id, "held", "$3") + `
			from graph_nodes held where held.kind = ` + kind + ` and held.id = ` + id + `), false)`
	}
	placed := func(kind, id string) string {
		return `select newest.to_kind, newest.to_id from (
				` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.to_kind, t.to_id, t.seq, t.asserted`,
			`t.from_kind = `+kind+` and t.from_id = `+id+` and t.kind = '`+graphstore.TuplePartOf+`'
					and t.to_kind <> '`+graphstore.KindValue+`' and t.seq <= $5`) + `
			) newest
			where newest.asserted
			order by newest.seq desc
			limit 1`
	}
	anchored := func(toKind, toID string) string {
		return `case when ` + toKind + ` = '` + refs.BlockNodeKind + `' then ` + refs.NamedBlockSQL(toID) + ` else ` + toID + ` end`
	}
	return `
	with recursive climb (start_kind, start_id, kind, id, depth, closed) as (
		select start.kind, start.id, start.kind, start.id, 0, ` + overtaken(`start.kind`, `start.id`) + `
		from unnest($1::text[], $2::text[]) as start (kind, id)
		union all
		select climb.start_kind, climb.start_id, up.kind, up.id, climb.depth + 1, ` + overtaken(`up.kind`, `up.id`) + `
		from climb
		cross join lateral (
			select split_part(climb.id, '/', 1), split_part(split_part(climb.id, '#', 1), '/', 2), true
			where climb.kind in (` + itemBlocks + `)
			union all
			` + refs.TreeParentSQL(`climb.kind`, `climb.id`, placed, anchored) + `
		) up (kind, id, conversed)
		where not climb.closed and climb.kind <> '` + graphstore.KindIssue + `' and climb.depth < $4
	)
	select distinct climb.start_kind, climb.start_id from climb where climb.closed`
}

// closedAbove is each of starts, nodes of an issue above that a node of a walk's second part stands
// under, that is closed in the tree of its own issue, for who, at cut (closedAboveStatement): it,
// or a node above it in that tree up to that issue's node, is overtaken as who may see it. That
// issue's tree read draws the requirement of the walk's issue under such a node, marked with its
// issue, inside the overtaken node's subtree, which R7 closes with it. The climb ends at that
// issue's node: no tree read draws the requirement under an issue above that one, since the walk of
// an issue does not enter an issue under it. It sends nothing where starts is empty, as on every
// issue whose tree holds no node of the walk's second part under a requirement.
func closedAbove(ctx context.Context, q queryer, who model.Actor, starts []refs.Target, cut refs.TreeCut) (map[refs.Target]bool, error) {
	if len(starts) == 0 {
		return nil, nil
	}
	kinds, ids := make([]string, len(starts)), make([]string, len(starts))
	for index, start := range starts {
		kinds[index], ids[index] = start.Kind, start.ID
	}
	seq, _ := treeCutBounds(cut)
	rows, err := q.Query(ctx, closedAboveStatement(), kinds, ids, refs.VisibilityArg(who), aboveClimbDepth, seq)
	if err != nil {
		return nil, fmt.Errorf("climb the trees above %d nodes: %w", len(starts), err)
	}
	defer rows.Close()
	closed := make(map[refs.Target]bool, len(starts))
	for rows.Next() {
		var start refs.Target
		if err := rows.Scan(&start.Kind, &start.ID); err != nil {
			return nil, fmt.Errorf("read a node closed above: %w", err)
		}
		closed[start] = true
	}
	return closed, rows.Err()
}

// closed says whether the node target, or a node above it in the walk, is overtaken: by its own
// node's state, or, for an `:::ask` block, by its ask node's (questions); and, where the climb
// leaves the walk at a node of an issue above, whether that node is closed in its own issue's tree
// (above).
func (read treeRequirements) closed(target refs.Target) bool {
	for at, steps := target, 0; at != (refs.Target{}) && steps <= len(read.parents); steps++ {
		if read.above[at] {
			return true
		}
		state := read.nodes[at].State
		if ask, held := read.questions[at]; held {
			state = read.nodes[ask].State
		}
		if state == graphstore.StateOvertaken {
			return true
		}
		at = read.parents[at]
	}
	return false
}

// coverTreeRequirements is the coverage over the tuples of each requirement of read, the
// requirements of the issue issueKey's tree, for who: what of the nodes of issues serves it, its
// proof, its state and its gaps, as issueCoverage answers it, with the whole text each one's
// words and text_tree are read from and the footnotes that text calls that its document defines
// outside the block (readFootnotes). With servedOnly, a requirement no check of issues serves is
// left out, as a view lists only the requirements of its ancestor that its checks serve. While a
// document of the issue owes its block index, no requirement is marked as lacking a check or a plan task.
func (s *server) coverTreeRequirements(ctx context.Context, q queryer, who model.Actor, issueKey string, read treeRequirements, issues []string, hasPlan, servedOnly, owed bool) ([]model.RequirementCoverage, []typedBlockText, error) {
	if len(read.visible) == 0 {
		return nil, nil, nil
	}
	serving, err := servesInto(ctx, q, read.ids, read.cut)
	if err != nil {
		return nil, nil, err
	}
	checks, proof, err := readServingChecks(ctx, q, who, serving, issues, read.cut)
	if err != nil {
		return nil, nil, err
	}
	facts, err := refs.TreeFactsOf(ctx, q, read.visible, read.cut)
	if err != nil {
		return nil, nil, err
	}
	documents, err := blockDocuments(ctx, q, read.ids)
	if err != nil {
		return nil, nil, err
	}
	texts := make([]typedBlockText, 0, len(read.visible))
	for _, target := range read.visible {
		if servedOnly && !slices.ContainsFunc(serving[target.ID], func(from refs.Target) bool {
			return checks[from].typ == graphstore.BlockTypeCheck
		}) {
			continue
		}
		texts = append(texts, typedBlockText{target: target, document: documents[target.ID].id, whole: facts[target].Values[graphstore.AttributeText]})
	}
	s.readFootnotes(ctx, "GET /api/v1/issues/{key}/coverage or /api/v2/issues/{key}/coverage", texts)
	requirements := make([]model.RequirementCoverage, 0, len(texts))
	for _, block := range texts {
		target := block.target
		_, blockID, _ := strings.Cut(target.ID, "#")
		requirement := model.RequirementCoverage{
			BlockID: blockID, State: cmp.Or(read.nodes[target].State, graphstore.StateLive), Gaps: []string{}, Proof: []model.RequirementProof{},
		}
		requirement.Ref, _ = text.FormatBlockRef(text.Ref{Kind: "block", IssueKey: issueKey, ID: cmp.Or(documents[target.ID].slug, "spec"), Block: blockID})
		if node, err := typedBlockOf(block.whole, requirementBlockType, block.source.labels); err == nil && node != nil {
			requirement.Text = blockWords(node)
		}
		closed := read.closed(target)
		proved := false
		for _, from := range serving[target.ID] {
			check, serves := checks[from]
			if !serves {
				continue
			}
			switch check.typ {
			case graphstore.BlockTypeCheck:
				requirement.Checks++
				if !closed {
					requirement.Proof = append(requirement.Proof, model.RequirementProof{Check: from.ID, Issue: check.issue, Proves: proof[from]})
					proved = proved || proof[from] == provesPass
				}
			case planTaskBlockType:
				requirement.PlanTasks++
			}
		}
		switch {
		case closed:
			requirement.Coverage = "closed"
		case requirement.State == graphstore.StateProposed:
			requirement.Coverage = graphstore.StateProposed
		case requirement.Checks == 0:
			requirement.Coverage = "gap"
		case proved:
			requirement.Coverage = "proved"
		default:
			requirement.Coverage = "unproven"
		}
		if !closed && requirement.State != graphstore.StateProposed && !owed {
			if requirement.Checks == 0 {
				requirement.Gaps = append(requirement.Gaps, noCheckReason)
			}
			if hasPlan && requirement.PlanTasks == 0 {
				requirement.Gaps = append(requirement.Gaps, noPlanTaskReason)
			}
		}
		requirements = append(requirements, requirement)
	}
	return requirements, texts, nil
}

// typedBlockText is what a read over the tuples holds of one typed block node it draws: the node,
// the id of the document it is a block of (refs.BlockDocumentSQL), "" where no row names one, its
// whole text - its text value, its slice of that document's rendering - and source, what its words
// and its text_tree are read with beside that text (blockTreeSource), which readFootnotes fills.
type typedBlockText struct {
	target          refs.Target
	document, whole string
	source          blockTreeSource
}

// readFootnotes fills the source of each of texts whose whole text holds a call at all (`[^`) and
// whose document is known: the footnotes that text calls that its document defines outside the
// block, read from the parse of that document as it stands, as the batched reference read reads a
// block's (calledFootnotes), from at most footnoteDocumentsMax documents, the rest logged under
// route (footnoteDocuments.warnUnread). The text is a slice of its document, so it holds no
// definition the document writes outside the block, and read alone it reads a call of such a
// label as text, where the document reads, and the browser editor holds, a reference: the
// coverage and the results reads read the block's words (typedBlockOf) and its tree
// (registerBlockTree) with these labels, so one block answers one tree in each read that draws it
// and its words leave out each call its document reads as a reference. Every other text keeps no
// labels and reads no document.
func (s *server) readFootnotes(ctx context.Context, route string, texts []typedBlockText) {
	var keys []int
	var drawn map[int]drawnText
	for index, block := range texts {
		if block.document == "" || !strings.Contains(block.whole, "[^") {
			continue
		}
		if drawn == nil {
			drawn = map[int]drawnText{}
		}
		_, blockID, _ := strings.Cut(block.target.ID, "#")
		keys = append(keys, index)
		drawn[index] = drawnText{block: refs.DocumentBlock{ArtifactID: block.document, BlockID: blockID}, text: block.whole}
	}
	if len(keys) == 0 {
		return
	}
	var budget footnoteDocuments
	called, _ := calledFootnotes(ctx, s, keys, drawn, 0, &budget)
	budget.warnUnread(route)
	for index, source := range called {
		texts[index].source = source
	}
}

// typedBlockOf is the first block of blockType in whole, a typed block node's whole text, with the
// prefix its containers write before each of its lines after the first taken off (fencePrefix,
// withoutPrefix), as its text_tree is cut from it (registerTreeTexts), so a block in a quote or a
// list item reads as one at the document's top level does, and read with a stand-in definition
// after it of each of labels, the footnotes it calls that its document defines outside it
// (pmdoc.WithStandInDefinitions, readFootnotes): a call of such a label reads in it as the
// footnote reference its document holds, and not as words, as the document's own parse reads it.
// It is nil where whole holds no such block.
func typedBlockOf(whole, blockType string, labels []string) (*pmdoc.Node, error) {
	parsed, err := pmdoc.ParseRendering(pmdoc.WithStandInDefinitions(withoutPrefix(whole, fencePrefix(whole)), labels))
	if err != nil {
		return nil, err
	}
	var block *pmdoc.Node
	pmdoc.Walk(parsed, func(node *pmdoc.Node) bool {
		if node.Type == blockType {
			block = node
		}
		return block == nil
	})
	return block, nil
}

// registerTreeTexts registers with trees, the request's own reader, nil for a caller that asked
// for no tree, the text_tree of each of requirements, the rows the answer carries, from the whole
// text at its index of texts with the footnotes it calls (registerBlockTree), once the rows have
// stopped growing; with no reader it cuts no text.
func registerTreeTexts(trees *displayTreeReader, requirements []model.RequirementCoverage, texts []typedBlockText) {
	if trees == nil {
		return
	}
	for index, block := range texts {
		registerBlockTree(trees, pmdoc.DisplayLatest, &requirements[index].TextTree, blockTextContent(block.whole, true, fencePrefix(block.whole)), block.source)
	}
}

// planTaskBlockType is the typed block a plan node is.
const planTaskBlockType = "plan_task"

// servingTypes is the types of typed block a node that serves a requirement is: a check, and a plan
// node.
var servingTypes = []string{graphstore.BlockTypeCheck, planTaskBlockType}

// servingNodeSQL is the one rule of whether the block node of the graph_nodes row node serves the
// requirement a current serves tuple of it names (servesInto), which the coverage read
// (readServingChecks) and the tree read's count of the checks (requirementChecksStatement) each
// read through: a block node of one of the issues issues names, by the issue its address begins
// with (treeIssueOf), at any state of its own but gone, proposed - a question still open - and
// overtaken, which is closed, whatever state a node above it holds, that the reader whose
// credential reader binds may see (the block loader's predicate). Which types serve is each read's
// own: the coverage read reads checks and plan nodes (servingTypes), the tree read counts checks.
// It is built at each read, as the block loader's predicate is: the registry the predicate reads is
// filled by refs' init.
func servingNodeSQL(node, issues, reader string) string {
	return node + `.kind = '` + refs.BlockNodeKind + `' and split_part(` + node + `.id, '/', 1) = any(` + issues + `::text[])
	  and ` + node + `.state not in ('` + graphstore.StateGone + `', '` + graphstore.StateProposed + `', '` + graphstore.StateOvertaken + `')
	  and ` + refs.VisibleKindRow(refs.BlockNodeKind, node, reader)
}

// readServingChecks reads, in one statement, each node serving names that serves for issues and
// who (servingNodeSQL) and that is a check or a plan node (servingTypes): its type and current text
// sum (its document_blocks row) and its issue, and for a check where its newest result that stands
// leaves it (checkProof), read off the result nodes under it.
func readServingChecks(ctx context.Context, q queryer, who model.Actor, serving map[string][]refs.Target, issues []string, cut refs.TreeCut) (map[refs.Target]servingCheck, map[refs.Target]string, error) {
	var ids []string
	held := map[refs.Target]bool{}
	for _, froms := range serving {
		for _, from := range froms {
			if from.Kind == refs.BlockNodeKind && !held[from] {
				held[from] = true
				ids = append(ids, from.ID)
			}
		}
	}
	checks := map[refs.Target]servingCheck{}
	proof := map[refs.Target]string{}
	if len(ids) == 0 {
		return checks, proof, nil
	}
	rows, err := q.Query(ctx, `
		select g.id, d.type, d.text_sha256
		from graph_nodes g
		join document_blocks d on d.node_id = g.id
		where g.id = any($1::text[]) and d.type = any($2::text[]) and `+servingNodeSQL("g", "$3", "$4"),
		ids, servingTypes, issues, refs.VisibilityArg(who))
	if err != nil {
		return nil, nil, fmt.Errorf("read the nodes that serve the requirements: %w", err)
	}
	defer rows.Close()
	var checkTargets []refs.Target
	for rows.Next() {
		var id string
		var check servingCheck
		if err := rows.Scan(&id, &check.typ, &check.sum); err != nil {
			return nil, nil, fmt.Errorf("read the nodes that serve the requirements: %w", err)
		}
		target := refs.Target{Kind: refs.BlockNodeKind, ID: id}
		check.issue = treeIssueOf(target)
		checks[target] = check
		if check.typ == graphstore.BlockTypeCheck {
			checkTargets = append(checkTargets, target)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the nodes that serve the requirements: %w", err)
	}
	rows.Close()
	results, err := refs.TreeChildren(ctx, q, checkTargets, cut)
	if err != nil {
		return nil, nil, err
	}
	var resultTargets []refs.Target
	for _, child := range results {
		if child.Node.Kind == graphstore.KindResult {
			resultTargets = append(resultTargets, child.Node)
		}
	}
	facts, err := refs.TreeFactsOf(ctx, q, resultTargets, cut)
	if err != nil {
		return nil, nil, err
	}
	newest := map[refs.Target]refs.TreeChild{}
	for _, child := range results {
		if child.Node.Kind != graphstore.KindResult {
			continue
		}
		if _, retracted := facts[child.Node].Values[graphstore.AttributeRetracted]; retracted {
			continue
		}
		if held, set := newest[child.Parent]; !set || child.MadeAt.After(held.MadeAt) ||
			child.MadeAt.Equal(held.MadeAt) && child.Node.ID > held.Node.ID {
			newest[child.Parent] = child
		}
	}
	for _, target := range checkTargets {
		proof[target] = checkProof(newest, facts, target, checks[target].sum)
	}
	return checks, proof, nil
}

// checkProof is where the newest result that stands of the check target leaves it, against the
// text sum the check holds now.
func checkProof(newest map[refs.Target]refs.TreeChild, facts map[refs.Target]refs.TreeFacts, target refs.Target, sum string) string {
	result, held := newest[target]
	if !held {
		return provesNone
	}
	values := facts[result.Node].Values
	switch {
	case values[graphstore.AttributeVerdict] != provesPass:
		return provesFail
	case values[graphstore.AttributeCheckSHA256] != sum:
		return provesReworded
	}
	return provesPass
}

// blockDocument is the document a block node is a block of, as the block's row names it
// (refs.BlockDocumentSQL): its id and its slug.
type blockDocument struct{ id, slug string }

// blockDocuments is the document each block node of ids is a block of (blockDocument), by the
// node's id.
func blockDocuments(ctx context.Context, q queryer, ids []string) (map[string]blockDocument, error) {
	rows, err := q.Query(ctx, `
		select d.node_id, doc.id::text, doc.slug from document_blocks d
		cross join lateral (select `+refs.BlockDocumentSQL("d")+` as id) owner
		join artifacts doc on doc.id = owner.id
		where d.node_id = any($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the documents of %d blocks: %w", len(ids), err)
	}
	defer rows.Close()
	documents := map[string]blockDocument{}
	for rows.Next() {
		var id string
		var document blockDocument
		if err := rows.Scan(&id, &document.id, &document.slug); err != nil {
			return nil, fmt.Errorf("read the documents of %d blocks: %w", len(ids), err)
		}
		documents[id] = document
	}
	return documents, rows.Err()
}

// verificationChecks answers the check nodes of documentID that the issue's Verification query
// takes, in the tree's order (docs' IssueTree.Takes). It reads the words and attributes from each
// node's text value, read with the footnotes it calls that its document defines outside it
// (readFootnotes), and its version and text sum from its document_blocks row. trees is the
// request's reader, nil for a caller that asked for none. Its one caller reads on the pool, outside
// any transaction, so it sends no `set local jit = off` (refs.TurnJITOff), which would change
// nothing there.
func (s *server) verificationChecks(ctx context.Context, q queryer, issueKey, documentID string, trees *displayTreeReader) ([]model.CheckBlock, error) {
	tree, err := docs.WalkIssueTree(ctx, q, issueKey, refs.TreeCut{})
	if err != nil {
		return nil, err
	}
	taken, _ := tree.Takes(graphstore.QueryVerification)
	var targets []refs.Target
	var ids []string
	for _, index := range taken {
		node := tree.Nodes[index]
		if node.Kind == refs.BlockNodeKind && node.Type == graphstore.BlockTypeCheck {
			targets = append(targets, refs.Target{Kind: node.Kind, ID: node.ID})
			ids = append(ids, node.ID)
		}
	}
	checks := []model.CheckBlock{}
	if len(targets) == 0 {
		return checks, nil
	}
	facts, err := refs.TreeFactsOf(ctx, q, targets, tree.Cut)
	if err != nil {
		return nil, err
	}
	type row struct {
		document, room, slug, sum string
		version                   int
	}
	held := map[string]row{}
	rows, err := q.Query(ctx, `
		select d.node_id, owner.id::text, d.artifact_id::text, doc.slug, d.changed_version, d.text_sha256
		from document_blocks d
		cross join lateral (select `+refs.BlockDocumentSQL("d")+` as id) owner
		join artifacts doc on doc.id = owner.id
		where d.node_id = any($1) and doc.id = $2`, ids, documentID)
	if err != nil {
		return nil, fmt.Errorf("read the checks of %s: %w", issueKey, err)
	}
	for rows.Next() {
		var id string
		var read row
		if err := rows.Scan(&id, &read.document, &read.room, &read.slug, &read.version, &read.sum); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the checks of %s: %w", issueKey, err)
		}
		held[id] = read
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the checks of %s: %w", issueKey, err)
	}
	texts := make([]typedBlockText, 0, len(targets))
	for _, target := range targets {
		if read, found := held[target.ID]; found {
			texts = append(texts, typedBlockText{target: target, document: read.document, whole: facts[target].Values[graphstore.AttributeText]})
		}
	}
	s.readFootnotes(ctx, "GET /api/v1/issues/{key}/results or /api/v2/issues/{key}/checks", texts)
	for _, block := range texts {
		node, err := typedBlockOf(block.whole, graphstore.BlockTypeCheck, block.source.labels)
		if err != nil {
			return nil, fmt.Errorf("read the check %s: %w", block.target.ID, err)
		}
		var check model.CheckBlock
		if node != nil {
			check = docs.CheckBlockOf(node)
			check.Text = blockWords(node)
		}
		read := held[block.target.ID]
		_, check.BlockID, _ = strings.Cut(block.target.ID, "#")
		check.IssueKey, check.ArtifactID, check.RowArtifactID = issueKey, read.document, read.room
		check.Version, check.SHA256, check.Results = read.version, read.sum, []model.CheckResult{}
		check.Ref, _ = text.FormatBlockRef(text.Ref{Kind: "block", IssueKey: issueKey, ID: read.slug, Block: check.BlockID})
		checks = append(checks, check)
	}
	if trees != nil {
		for index, block := range texts {
			registerBlockTree(trees, pmdoc.DisplayLatest, &checks[index].TextTree, blockTextContent(block.whole, true, fencePrefix(block.whole)), block.source)
		}
	}
	return checks, nil
}
