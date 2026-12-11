package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// The issue tree read assembles legacy sources: the issue row, its artifacts, document blocks
// (docs.Service.TextWithBlocks), Decisions entries, asks, comments and conversation messages.
// refs.Nodes and issueTreeBlockFacts apply visibility and resolve node identity, author and state.
// issue_tree_page.go cuts the resulting walk into bounded pages.

// issueTreeQuery is GET /api/v1/issues/{key}/tree's query: the cursor of a page past the first of
// one comment page, and the position the comment page starts after.
type issueTreeQuery struct {
	// View selects one fixed scope or filter. Absent, the route reads the retained skeleton.
	View string `query:"view" enum:"conversation,graph,spec,verification,decisions"`
	// Kind is a repeated OR-filter over tree candidates, with visible ancestors as context.
	Kind []string `query:"kind"`
	// V names a version of a view's query node beside view. The route serves no historical
	// content, so it refuses every v, a well-formed one included, 400 INVALID_QUERY.
	V string `query:"v"`
	// Cursor is where a page past the first starts: the cursor the page before it answered,
	// sent back beside the same comments_before. One of another shape, of another reader, beside
	// another comments_before, or naming no node of the read is refused 400 INVALID_QUERY.
	Cursor string `query:"cursor"`
	// CommentsBefore is `<made_at>,<id>` (made_at in RFC 3339, UTC, with microseconds), the
	// comments_before a read answered: the read answers the next comment page, the newest
	// comments older than it, and no other node of the tree.
	CommentsBefore string `query:"comments_before"`
	// Frame asks a filter for visible totals and the marked memo; 1/0 and true/false are accepted.
	Frame bool `query:"frame" bool:"numeric"`
}

const (
	treeRoleTree    = "tree"
	treeRoleQuery   = "query"
	treeRoleContext = "context"
	// treeMemoType is the typed block an issue's memo is: the callout its spec opens with.
	treeMemoType = "callout"
	// The views view= names (issueTreeQuery.View).
	treeViewSpec         = "spec"
	treeViewVerification = "verification"
	treeViewDecisions    = "decisions"
	treeViewConversation = "conversation"
	treeViewGraph        = "graph"
)

// getIssueTree is GET /api/v1/issues/{key}/tree.
func (s *server) getIssueTree(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	asked, err := parseIssueTreeQuery(r.URL.Query(), who)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	walk, err := s.readIssueTree(r.Context(), who, r.PathValue("key"), asked)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.answerIssueTree(w, r, walk, asked)
}

// answerIssueTree writes the page of walk that asked names, within the server's page size of
// nodes: the answer GET /api/v1/issues/{key}/tree and its /api/v2 successor share.
func (s *server) answerIssueTree(w http.ResponseWriter, r *http.Request, walk *issueTreeWalk, asked treeQuery) {
	planner := newTreePagePlanner(s, r.Context(), wantsDisplayTrees(r), walk, asked, min(cmp.Or(s.deps.TreePageNodes, contracts.TreePageMaxNodes), contracts.TreePageMaxNodes))
	s.writeIssueTreePage(w, r, planner)
}

// issueTreeWalk is one comment page of an issue's tree, walked: its nodes in the walk's order
// (nodes), the index of each (at), the relations the store holds from each to another node of the
// read (tuples), and the context nodes each names (names): the parent the read holds no tree node
// of, first, then each far end of its tuples that is a context node; every context node a node
// names (contexts), with the relations the store holds from it to another node of the read
// (contextTuples); the issue's role documents and its other documents (listed, on the first
// comment page alone); and the comment page itself. A node the page answers as context (a
// comment on returned text) is one of nodes, and names no context.
type issueTreeWalk struct {
	key           string
	documents     model.IssueTreeDocuments
	nodes         []model.IssueTreeNode
	at            map[refs.Target]int
	tuples        [][]model.IssueTreeTuple
	names         [][]refs.Target
	contexts      map[refs.Target]model.IssueTreeNode
	contextTuples map[refs.Target][]model.IssueTreeTuple
	sources       map[refs.Target]blockTreeSource
	listed        []model.IssueTreeDocumentNode
	window        treeCommentWindow
	first         bool
	counts        *model.IssueTreeCounts
}

// issueTreeCandidate is one node of the tree before the walk orders it: the node as the page
// answers it, but for its parent, which the walk names (issueTreeBuilder.walk); the parent its
// source names, by its store kind and id, the zero target for the issue's own node; and where it
// stands among its siblings (treeSibling).
type issueTreeCandidate struct {
	node    model.IssueTreeNode
	parent  refs.Target
	sibling treeSibling
}

// treeSibling is where a node stands among the children of its parent (compareTreeSiblings): its
// class - the memo, then the conversation (an ask, a comment, a message), then a document's typed
// blocks - when it was made, and its place in its documents: the band of its document (spec 0,
// Verification 1, plan 2, every other document 3 and up in the issue's order, and past them a node
// that is in no document) and its position there.
type treeSibling struct {
	class    int
	madeAt   time.Time
	band     int
	position int
}

const (
	treeClassMemo = iota
	treeClassConversation
	treeClassBlock
)

// treeNoBand is the band of a node that stands in no document, after every document's.
const treeNoBand = 1 << 30

// compareTreeSiblings orders two children of one parent: by class; a conversation node by when it
// was made, then by its place, then by kind and id; a typed block by its place, then by id.
func compareTreeSiblings(left, right *issueTreeCandidate) int {
	a, b := left.sibling, right.sibling
	if order := cmp.Compare(a.class, b.class); order != 0 {
		return order
	}
	if a.class == treeClassConversation {
		if order := a.madeAt.Compare(b.madeAt); order != 0 {
			return order
		}
	}
	if order := cmp.Compare(a.band, b.band); order != 0 {
		return order
	}
	if order := cmp.Compare(a.position, b.position); order != 0 {
		return order
	}
	if order := strings.Compare(left.node.Kind, right.node.Kind); order != 0 {
		return order
	}
	return strings.Compare(left.node.ID, right.node.ID)
}

// issueTreeBuilder gathers one comment page of the tree's candidates from its sources, then walks
// them (walk).
type issueTreeBuilder struct {
	s           *server
	ctx         context.Context
	who         model.Actor
	key         string
	issue       refs.Target
	first       bool
	refKeys     map[string]string
	nodes       map[refs.Target]*issueTreeCandidate
	contexts    map[refs.Target]model.IssueTreeNode
	documents   model.IssueTreeDocuments
	listed      []model.IssueTreeDocumentNode
	above       map[refs.Target]refs.Target
	textTargets map[[2]string]refs.Target
	sources     map[refs.Target]blockTreeSource
	// replied is the tree's own parent of each comment and message whose row names one
	// (treeCommentParent, treeMessageParent); replyBlocks is the block each reply names, and
	// pointers the ones the reader may see, answered as the reply's replies_to_block.
	replied     map[refs.Target]refs.Target
	replyBlocks map[refs.Target]string
	pointers    map[refs.Target]*model.IssueTreeEnd
	// spans is where each typed block's Markdown stands in its document, which cutHiddenText
	// reads to take a hidden block's words out of the blocks that hold it; cuts is every hole it
	// took out of each document, by artifact id, which it cuts from a block again each time.
	spans map[refs.Target]treeTextSpan
	cuts  map[string][][2]int
	// blockTargets is the node each typed block a read of a document entered stands for, by
	// artifact id and block id, across every read of that document (textTargets); tried is each
	// block address loadTreeBlocks asked a document for.
	blockTargets map[[2]string]refs.Target
	tried        map[refs.Target]bool
	selection    treeQuery
	evidence     treeEvidence
}

// treeTextSpan is a typed block's Markdown range [from, to) in its document's text.
type treeTextSpan struct {
	artifact, markdown string
	from, to           int
}

// readIssueTree reads the comment page asked names of the issue key's tree for who, walked
// (issueTreeWalk). The first comment page, the one no comments_before names, holds the skeleton
// of the tree beside its comments: the issue, its role documents' typed blocks and the blocks the
// Decisions read names in its other documents, its asks and the messages of its conversation
// (conversationMessages). Every comment page holds the comments of the conversation alone
// (conversationComments). A key that names no issue is pgx.ErrNoRows, which answers 404
// NOT_FOUND.
func (s *server) readIssueTree(ctx context.Context, who model.Actor, key string, asked treeQuery) (*issueTreeWalk, error) {
	if asked.cursor != nil && asked.cursor.Issue != key {
		return nil, errorf(apicode.InvalidQuery, "cursor belongs to another issue: read the first page again")
	}
	pool := s.deps.Store.Pool
	var title string
	if err := pool.QueryRow(ctx, `select i.title from issues i where i.key = $1`, key).Scan(&title); err != nil {
		return nil, err
	}
	b := &issueTreeBuilder{
		s: s, ctx: ctx, who: who, key: key, first: asked.before == nil, selection: asked,
		issue:        refs.Target{Kind: graphstore.KindIssue, ID: key},
		refKeys:      map[string]string{},
		nodes:        map[refs.Target]*issueTreeCandidate{},
		contexts:     map[refs.Target]model.IssueTreeNode{},
		above:        map[refs.Target]refs.Target{},
		textTargets:  map[[2]string]refs.Target{},
		replied:      map[refs.Target]refs.Target{},
		replyBlocks:  map[refs.Target]string{},
		pointers:     map[refs.Target]*model.IssueTreeEnd{},
		spans:        map[refs.Target]treeTextSpan{},
		cuts:         map[string][][2]int{},
		blockTargets: map[[2]string]refs.Target{},
		tried:        map[refs.Target]bool{},
	}
	asks, err := b.readTreeAsks()
	if err != nil {
		return nil, err
	}
	comments, err := readOwnerComments(ctx, pool, owner{IssueKey: &key}, "")
	if err != nil {
		return nil, fmt.Errorf("read the comments of %s: %w", key, err)
	}
	for _, comment := range comments {
		parent, chosen := treeCommentParent(comment)
		b.recordReply(refs.Target{Kind: graphstore.KindComment, ID: comment.ID}, parent, chosen, comment.RepliesToBlock)
	}
	conversation, err := b.conversationComments(comments, asks)
	if err != nil {
		return nil, err
	}
	artifacts, err := b.readArtifacts()
	if err != nil {
		return nil, err
	}
	if b.first {
		b.nodes[b.issue] = &issueTreeCandidate{node: model.IssueTreeNode{
			Kind: graphstore.KindIssue, ID: key, Supertag: graphstore.KindIssue, Text: title,
			Attributes: map[string]string{}, Converted: new(bool), Documents: &b.documents,
		}}
	}
	items, err := b.readAsks(artifacts, asks)
	if err != nil {
		return nil, err
	}
	if b.first {
		// The issue's own node reads its facts beside the first comment page's other items.
		items = append(items, b.issue)
	}
	narrowing := asked.selects()
	// No view keeps a message or a comment, and neither stands above anything but its own kind,
	// so a view or kind read reads each only where its kinds select it.
	if b.first && (!narrowing || asked.selectsConversationKind(graphstore.KindMessage)) {
		messages, err := b.readMessages()
		if err != nil {
			return nil, err
		}
		items = append(items, messages...)
	}
	selected := conversation
	commentRoles := map[string]string{}
	if narrowing {
		// Membership is decided before admitting threads anchored on the returned text.
		if asked.selectsConversationKind(graphstore.KindComment) {
			items = append(items, b.addComments(conversation)...)
		}
		if err := b.resolveItems(items); err != nil {
			return nil, err
		}
		if err := b.readTreeEvidence(); err != nil {
			return nil, err
		}
		b.fillTreeFilterCounts()
		if err := b.selectTree(); err != nil {
			return nil, err
		}
		items = nil
		selected = conversation[:0]
		for _, comment := range conversation {
			target := refs.Target{Kind: graphstore.KindComment, ID: comment.ID}
			if candidate := b.nodes[target]; candidate != nil {
				selected = append(selected, comment)
				commentRoles[comment.ID] = candidate.node.Role
				// The comment page enters the selected comments it holds again.
				delete(b.nodes, target)
			}
		}
	}
	// With no view and no kind, the threads on returned text are admitted while every ask the
	// read entered is still a node, and resolveItems reads the items once, after them.
	comments, onText := b.commentsOnReturnedText(comments, selected)
	if !b.first {
		// The same selection admits comments in every window, without repeating the skeleton.
		b.nodes = map[refs.Target]*issueTreeCandidate{}
		items = nil
	}
	window, err := treeCommentWindowOf(key, comments, asked)
	if err != nil {
		return nil, err
	}
	items = append(items, b.addComments(window.comments)...)
	for _, comment := range window.comments {
		if role := commentRoles[comment.ID]; role != "" {
			b.nodes[refs.Target{Kind: graphstore.KindComment, ID: comment.ID}].node.Role = role
		}
		if onText[comment.ID] {
			b.nodes[refs.Target{Kind: graphstore.KindComment, ID: comment.ID}].node.Role = treeRoleContext
		}
	}
	if err := b.resolveItems(items); err != nil {
		return nil, err
	}
	if err := b.resolveContexts(); err != nil {
		return nil, err
	}
	if err := b.resolveReplyBlocks(); err != nil {
		return nil, err
	}
	walk := b.walk()
	walk.window = window
	if err := b.readTuples(walk); err != nil {
		return nil, err
	}
	if err := b.readValues(walk); err != nil {
		return nil, err
	}
	return walk, nil
}

// readArtifacts records each artifact's reference key and the issue's role-document ids.
// readAsks reads the documents' blocks and counts the unopened documents.
func (b *issueTreeBuilder) readArtifacts() ([]model.Artifact, error) {
	rows, err := b.s.deps.Store.Pool.Query(b.ctx, issueArtifactsStatement, b.key)
	if err != nil {
		return nil, fmt.Errorf("read the documents of %s: %w", b.key, err)
	}
	artifacts, err := collectArtifacts(rows)
	if err != nil {
		return nil, fmt.Errorf("read the documents of %s: %w", b.key, err)
	}
	for index, artifact := range artifacts {
		b.refKeys[artifact.ID] = artifact.RefKey
		band, role := treeDocumentBand(artifact, index)
		if !role {
			continue
		}
		id := artifact.ID
		switch band {
		case 0:
			b.documents.Spec = &id
		case 1:
			b.documents.Verification = &id
		case 2:
			b.documents.Plan = &id
		}
	}
	b.listed = []model.IssueTreeDocumentNode{}
	return artifacts, nil
}

// treeDocumentBand is the band of artifact, the index-th document of the issue's list: the spec
// 0, the Verification document 1, the plan 2, and every other document 3 and up, in the list's
// order. role is whether it is one of the three.
func treeDocumentBand(artifact model.Artifact, index int) (band int, role bool) {
	if artifact.Kind != "doc" {
		return 3 + index, false
	}
	switch {
	case isSpecDocument(artifact):
		return 0, true
	case documentPlays(artifact, model.ArtifactRoleVerification):
		return 1, true
	case documentPlays(artifact, model.ArtifactRolePlan):
		return 2, true
	}
	return 3 + index, false
}

// readAsks enters the first comment page's nodes of the issue's documents and its asks: every
// typed block of each role document, and in its other documents each decision, reading and ask
// block the Decisions read names (decisionEntries); and every ask of the issue (asks), a question
// and an approval alike, as its own node, in its block where a document the read opens holds it
// and under the node its loader names where none does (resolveItems). A question carries its
// wording and answer as the Decisions read's entry answers them (treeAskOf); an approval request
// carries none. It lists each other document of kind doc with its block count, and answers the
// asks it entered, whose node facts resolveItems reads.
func (b *issueTreeBuilder) readAsks(artifacts []model.Artifact, asks []treeAsk) ([]refs.Target, error) {
	entries, decisions, err := b.s.decisionEntries(b.ctx, b.who, b.key, nil)
	if err != nil {
		return nil, err
	}
	// Entries were already read to load Decisions' named document blocks; only the Decisions view
	// and a framed read's totals ask which nodes they name.
	if b.selection.view == treeViewDecisions || b.selection.wantsFrame() {
		b.evidence.decisions = make(map[refs.Target]bool, len(entries))
		for _, entry := range entries {
			b.evidence.decisions[refs.Target{Kind: entry.Node.Kind, ID: entry.Node.ID}] = true
			for _, reading := range entry.Readings {
				b.evidence.decisions[refs.Target{Kind: reading.Node.Kind, ID: reading.Node.ID}] = true
			}
		}
	}
	blockAsks := make(map[[2]string]string, len(asks))
	for _, ask := range asks {
		if ask.block != "" {
			blockAsks[[2]string{ask.artifactID, ask.block}] = ask.id
		}
	}
	// What the Decisions read names in a document that is no role document: its decision
	// blocks, their readings and the blocks of its questions, by artifact id and block id.
	named := map[[2]string]bool{}
	namedDocuments := map[string]bool{}
	questions := map[string]decisionEntry{}
	name := func(artifactID, blockID string) {
		named[[2]string{artifactID, blockID}] = true
		namedDocuments[artifactID] = true
	}
	for _, entry := range entries {
		if entry.Node.Kind == graphstore.KindAsk {
			questions[entry.Node.ID] = entry
		}
		if entry.Document != nil {
			name(entry.Document.ArtifactID, entry.Document.BlockID)
		}
		for _, reading := range entry.Readings {
			if reading.ArtifactID != nil {
				name(*reading.ArtifactID, reading.BlockID)
			}
		}
	}
	var blocks []string
	for index, artifact := range artifacts {
		band, role := treeDocumentBand(artifact, index)
		count := 0
		switch {
		case role || namedDocuments[artifact.ID]:
			entered, listed, err := b.readDocument(artifact, band, role, named, blockAsks)
			if err != nil {
				return nil, err
			}
			blocks, count = append(blocks, entered...), listed
		case artifact.Kind == "doc" && b.first:
			// Only the first comment page lists document_nodes, so only it counts their blocks.
			listed, err := b.s.deps.Docs.Blocks(b.ctx, artifact.ID)
			if err != nil {
				return nil, fmt.Errorf("count the blocks of document %s of %s: %w", artifact.ID, b.key, err)
			}
			count = len(listed)
		}
		if b.first && !role && artifact.Kind == "doc" {
			b.listed = append(b.listed, model.IssueTreeDocumentNode{ArtifactID: artifact.ID, Slug: artifact.Slug, BlockCount: count})
		}
	}
	if err := b.resolveBlocks(blocks); err != nil {
		return nil, err
	}
	entered := make([]refs.Target, 0, len(asks))
	for _, ask := range asks {
		target := refs.Target{Kind: graphstore.KindAsk, ID: ask.id}
		candidate, held := b.nodes[target]
		if !held {
			// An ask written on no block of a document the read opens stands under the node its
			// loader names, read with its facts (resolveItems).
			candidate = &issueTreeCandidate{
				node:    model.IssueTreeNode{Kind: graphstore.KindAsk, ID: ask.id, Supertag: graphstore.KindAsk, Attributes: map[string]string{}},
				sibling: treeSibling{class: treeClassConversation, band: treeNoBand},
			}
			b.nodes[target] = candidate
		}
		candidate.node.Text = ask.question
		if entry, question := questions[ask.id]; question {
			candidate.node.Ask = treeAskOf(entry)
		}
		entered = append(entered, target)
	}
	byNode := treeDecisionsByNode(decisions)
	for _, entry := range entries {
		target := refs.Target{Kind: entry.Node.Kind, ID: entry.Node.ID}
		candidate := b.nodes[target]
		decision, decided := byNode[target]
		if candidate == nil || !decided {
			continue
		}
		candidate.node.Decision = treeDecisionOf(entry, decision)
		if target.Kind == refs.BlockNodeKind {
			candidate.node.Text = decision.Text
		}
	}
	return entered, nil
}

// treeAskOf is an ask's wording and answer as its entry of the Decisions read answers them.
func treeAskOf(entry decisionEntry) *model.IssueTreeAsk {
	ask := &model.IssueTreeAsk{
		Options: entry.Options, Urgency: deref(entry.Urgency), Multiple: entry.Multiple != nil && *entry.Multiple,
		AnswerState: deref(entry.AnswerState), Answer: entry.Answer, Selected: entry.Selected,
		AnsweredBy: entry.AnsweredBy, AnsweredAt: entry.AnsweredAt, Declined: entry.Declined,
		Resolution: entry.Resolution, DeclinedNote: entry.DeclinedNote,
	}
	if ask.Options == nil {
		ask.Options = []model.AskOption{}
	}
	return ask
}

// treeDecisionsByNode is each of decisions, the Decisions read's, by the node that holds it.
func treeDecisionsByNode(decisions []model.Decision) map[refs.Target]model.Decision {
	byNode := make(map[refs.Target]model.Decision, len(decisions))
	for _, decision := range decisions {
		byNode[refs.Target{Kind: decision.NodeKind, ID: decision.NodeID}] = decision
	}
	return byNode
}

// treeDecisionOf is a node's decision payload: decision as the Decisions read answers it, with
// its entry's uncertainty, the uncertainty's reason and its decider.
func treeDecisionOf(entry decisionEntry, decision model.Decision) *model.IssueTreeDecision {
	return &model.IssueTreeDecision{
		Decision: decision, Uncertainty: entry.Uncertainty, UncertaintyReason: entry.UncertaintyReason,
		DecidedBy: entry.DecidedBy,
	}
}

// readDocument enters the typed blocks of artifact the tree holds, as GET
// /api/v1/artifacts/{id}/blocks lists them: every typed block of a role document, and of any other
// document the blocks named names, each by its store address (refs.BlockAddress), or by its ask's
// node where an ask of the issue is written in it (blockAsks). Each stands under the nearest typed
// block the tree holds that holds it (refs.PlaceBlocks), else under the issue; the spec's first
// top-level block is the memo where it is a callout. It answers the addresses of the blocks it
// entered, whose facts resolveBlocks reads, and how many blocks the list holds.
func (b *issueTreeBuilder) readDocument(artifact model.Artifact, band int, role bool, named map[[2]string]bool, blockAsks map[[2]string]string) ([]string, int, error) {
	markdown, listed, err := b.s.deps.Docs.TextWithBlocks(b.ctx, artifact.ID)
	if err != nil {
		return nil, 0, fmt.Errorf("read the blocks of document %s of %s: %w", artifact.ID, b.key, err)
	}
	position := make(map[string]int, len(listed))
	for index, block := range listed {
		if _, held := position[block.ID]; !held {
			position[block.ID] = index
		}
	}
	// held is the block of the document each placed block stands in, -1 for its top level:
	// PlaceBlocks places a block under the nearest block above it that is a node, so every
	// parent it names is placed too, and it answers blocks in document order, parents first.
	unique, placements, parents := refs.PlaceBlocks(artifact.RefKey, listed)
	held := make(map[int]int, len(placements))
	memo := -1
	for at, index := range placements {
		held[index] = parents[at]
		if memo < 0 && parents[at] < 0 {
			memo = index
		}
	}
	if !role && b.selection.selects() {
		// A read a view or a kind selects keeps each named block's typed ancestors, though no
		// unrelated subtree of its document. A read with neither enters the named blocks alone,
		// each under the nearest typed block the tree holds, as the retained skeleton does.
		for _, index := range placements {
			if !named[[2]string{artifact.ID, unique[index].ID}] {
				continue
			}
			for above := held[index]; above >= 0; above = held[above] {
				if pmdoc.IsTypedBlock(unique[above].Type) {
					named[[2]string{artifact.ID, unique[above].ID}] = true
				}
			}
		}
	}
	// A block no typed block of the tree holds stands under the issue its document belongs to.
	root := b.issue
	if artifact.IssueKey != nil && *artifact.IssueKey != b.key {
		root = refs.Target{Kind: graphstore.KindIssue, ID: *artifact.IssueKey}
	}
	targets := make(map[int]refs.Target, len(placements))
	var addresses []string
	for _, index := range placements {
		block := unique[index]
		if !pmdoc.IsTypedBlock(block.Type) || !(role || named[[2]string{artifact.ID, block.ID}]) {
			continue
		}
		if block.Type == graphstore.KindAsk {
			if _, held := blockAsks[[2]string{artifact.ID, block.ID}]; !held {
				// A copied question has no second ask node. Its readings still stand under
				// the source ask. An unindexed question has no ask identity to invent.
				for _, attribute := range block.Attributes {
					if attribute.Name == "copied_from" && attribute.Value != "" {
						targets[index] = refs.Target{Kind: graphstore.KindAsk, ID: attribute.Value}
					}
				}
				continue
			}
		}
		address := refs.BlockAddress(artifact.RefKey, block.ID)
		target := refs.Target{Kind: refs.BlockNodeKind, ID: address}
		node := model.IssueTreeNode{
			Kind: target.Kind, ID: target.ID, BlockID: block.ID, Supertag: block.Type,
			Attributes: make(map[string]string, len(block.Attributes)),
			Text:       sliceMarkdown(markdown, block.From, block.To),
			Document:   &model.IssueTreeDocument{ArtifactID: artifact.ID, Slug: artifact.Slug, Position: position[block.ID]},
		}
		for _, attribute := range block.Attributes {
			node.Attributes[attribute.Name] = attribute.Value
		}
		class := treeClassBlock
		switch ask, asked := blockAsks[[2]string{artifact.ID, block.ID}]; {
		case asked && block.Type == graphstore.KindAsk:
			target = refs.Target{Kind: graphstore.KindAsk, ID: ask}
			node.Kind, node.ID, node.BlockID = target.Kind, target.ID, ""
			class = treeClassConversation
		case band == 0 && index == memo && block.Type == treeMemoType:
			class = treeClassMemo
			addresses = append(addresses, address)
		default:
			addresses = append(addresses, address)
		}
		parent := root
		for above := held[index]; above >= 0; above = held[above] {
			if typed, taken := targets[above]; taken {
				parent = typed
				break
			}
		}
		targets[index] = target
		if _, entered := b.nodes[target]; entered {
			continue
		}
		b.nodes[target] = &issueTreeCandidate{
			node: node, parent: parent,
			sibling: treeSibling{class: class, band: band, position: position[block.ID]},
		}
		if target.Kind == refs.BlockNodeKind {
			b.spans[target] = treeTextSpan{artifact: artifact.ID, markdown: markdown, from: block.From, to: block.To}
		}
	}
	for index, target := range targets {
		b.blockTargets[[2]string{artifact.ID, unique[index].ID}] = target
	}
	// Anchors can name a paragraph inside a returned typed block rather than its opening
	// block. Reuse the same placement chain to find the returned text that contains it: the
	// nearest typed block any read of the document entered, so a later read that names fewer
	// of its blocks moves no paragraph to a block further out.
	for _, index := range placements {
		for above := index; above >= 0; above = held[above] {
			if target, taken := b.blockTargets[[2]string{artifact.ID, unique[above].ID}]; taken {
				b.textTargets[[2]string{artifact.ID, unique[index].ID}] = target
				break
			}
		}
	}
	if b.first && strings.Contains(markdown, "[^") {
		texts := make(map[refs.Target]drawnText, len(targets))
		for index, target := range targets {
			if target.Kind != refs.BlockNodeKind {
				continue
			}
			texts[target] = drawnText{
				block: refs.DocumentBlock{ArtifactID: artifact.ID, BlockID: unique[index].ID},
				text:  b.nodes[target].node.Text,
			}
		}
		called := footnotesCalledIn(footnoteParseOf(markdown, artifact.ID, false), texts)
		if len(called) > 0 && b.sources == nil {
			b.sources = map[refs.Target]blockTreeSource{}
		}
		for target, source := range called {
			b.sources[target] = source
		}
	}
	return addresses, len(listed), nil
}

// issueTreeBlockFactsStatement reads, for each block address of $1 the acting credential $2 may
// see (refs.VisibleKind), the state and visibility the store holds for it (refs.StoredNodeJoin,
// null where it holds no row, a block whose document still owes its block index), when and by
// whom its node was made, and the seq of its current part_of tuple, the placement the block index
// stated for it (refs.PlaceBlocks): the newest tuple to each far end, kept while it asserts
// (graphstore.CurrentTupleRead), and of those the newest, null where none stands.
var issueTreeBlockFactsStatement = func() string {
	join, columns := refs.StoredNodeJoin(`'`+refs.BlockNodeKind+`'`, `w.id`)
	return `select w.id, ` + columns + `, made.made_at, made.made_by, placement.seq
		from unnest($1::text[]) as w (id)
		` + join + `
		left join lateral (
			select n.made_at, n.made_by from graph_nodes n
			where n.kind = '` + refs.BlockNodeKind + `' and n.id = w.id
			offset 0
		) made on true
		left join lateral (
			select newest.seq from (
				` + graphstore.CurrentTupleRead(`t.to_kind, t.to_id`, `t.seq, t.asserted`,
		`t.from_kind = '`+refs.BlockNodeKind+`' and t.from_id = w.id and t.kind = '`+graphstore.TuplePartOf+`'
					and t.to_kind <> '`+graphstore.KindValue+`'`) + `
			) newest
			where newest.asserted
			order by newest.seq desc
			limit 1
		) placement on true
		where ` + refs.VisibleKind(refs.BlockNodeKind, `w.id`, `$2`)
}()

// resolveBlocks gives each block of addresses its author, state, visibility and made_at
// (issueTreeBlockFactsStatement), and takes out of the tree each block the reader may not see.
func (b *issueTreeBuilder) resolveBlocks(addresses []string) error {
	if len(addresses) == 0 {
		return nil
	}
	rows, err := b.s.deps.Store.Pool.Query(b.ctx, issueTreeBlockFactsStatement, addresses, refs.VisibilityArg(b.who))
	if err != nil {
		return fmt.Errorf("read the blocks of %s: %w", b.key, err)
	}
	defer rows.Close()
	seen := make(map[string]bool, len(addresses))
	for rows.Next() {
		var address string
		var stored refs.StoredNode
		var madeAt *time.Time
		var madeBy []byte
		var placed *int64
		if err := rows.Scan(&address, &stored.State, &stored.Visibility, &madeAt, &madeBy, &placed); err != nil {
			return fmt.Errorf("read a block of %s: %w", b.key, err)
		}
		candidate := b.nodes[refs.Target{Kind: refs.BlockNodeKind, ID: address}]
		if candidate == nil {
			continue
		}
		seen[address] = true
		candidate.node.State, candidate.node.Visibility = refs.StoredStateAndVisibility(stored)
		candidate.node.MadeAt, candidate.node.PlacementSeq = madeAt, placed
		if candidate.node.Author, err = treeAuthors(madeBy); err != nil {
			return fmt.Errorf("read the maker of block %s of %s: %w", address, b.key, err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the blocks of %s: %w", b.key, err)
	}
	var hidden []refs.Target
	for _, address := range addresses {
		if !seen[address] {
			target := refs.Target{Kind: refs.BlockNodeKind, ID: address}
			b.hide(target)
			hidden = append(hidden, target)
		}
	}
	b.cutHiddenText(hidden)
	return nil
}

// cutHiddenText takes the Markdown of each hidden block out of the text of every block the tree
// holds that holds it in the same document, so a typed block's text answers nothing of a block the
// reader may not see: neither its id nor its words. Every hole a document had taken out stays on
// the builder (cuts), and a block that holds a hole of hidden is cut again from all of them, so a
// later read of the document that hides one block more brings back none an earlier read hid.
func (b *issueTreeBuilder) cutHiddenText(hidden []refs.Target) {
	fresh := map[string][][2]int{}
	for _, target := range hidden {
		span, held := b.spans[target]
		if !held {
			continue
		}
		hole := [2]int{span.from, span.to}
		fresh[span.artifact] = append(fresh[span.artifact], hole)
		if !slices.Contains(b.cuts[span.artifact], hole) {
			b.cuts[span.artifact] = append(b.cuts[span.artifact], hole)
		}
	}
	if len(fresh) == 0 {
		return
	}
	for artifact := range fresh {
		slices.SortFunc(b.cuts[artifact], func(left, right [2]int) int { return cmp.Compare(left[0], right[0]) })
	}
	for target, span := range b.spans {
		candidate, held := b.nodes[target]
		if !held || !slices.ContainsFunc(fresh[span.artifact], func(hole [2]int) bool { return hole[0] >= span.from && hole[1] <= span.to }) {
			continue
		}
		var text strings.Builder
		at := span.from
		for _, hole := range b.cuts[span.artifact] {
			if hole[0] < at || hole[1] > span.to {
				// Before this block, outside it, or inside a hole already taken out.
				continue
			}
			text.WriteString(sliceMarkdown(span.markdown, at, hole[0]))
			at = hole[1]
		}
		text.WriteString(sliceMarkdown(span.markdown, at, span.to))
		candidate.node.Text = text.String()
	}
}

// hide takes target out of the tree, a node the reader may not see, and keeps the node its source
// placed it under, so a node under it stands under that one instead (lift).
func (b *issueTreeBuilder) hide(target refs.Target) {
	if candidate, held := b.nodes[target]; held {
		b.above[target] = candidate.parent
		delete(b.nodes, target)
	}
}

// treeAuthors decodes a node's made_by as the store holds it, one actor or a list of them, as its
// authors; null is none.
func treeAuthors(raw []byte) ([]model.Actor, error) {
	authors := []model.Actor{}
	switch {
	case len(raw) == 0 || string(raw) == "null":
		return authors, nil
	case raw[0] == '[':
		if err := json.Unmarshal(raw, &authors); err != nil {
			return nil, err
		}
		return authors, nil
	}
	var actor model.Actor
	if err := json.Unmarshal(raw, &actor); err != nil {
		return nil, err
	}
	return append(authors, actor), nil
}

// readMessages enters each message of the issue's conversation (conversationMessages) - of its
// roots (issueRootMessages) and every message under them (loadMessageReplyChains) - each with its
// body as its text, and answers them, whose node facts and parents resolveItems reads.
func (b *issueTreeBuilder) readMessages() ([]refs.Target, error) {
	roots, err := b.s.issueRootMessages(b.ctx, b.key)
	if err != nil {
		return nil, fmt.Errorf("read the messages of %s: %w", b.key, err)
	}
	ids := make([]string, len(roots))
	for index, root := range roots {
		ids[index] = root.ID
	}
	replies, err := b.s.loadMessageReplyChains(b.ctx, b.s.deps.Store.Pool, ids)
	if err != nil {
		return nil, fmt.Errorf("read the replies of the messages of %s: %w", b.key, err)
	}
	messages := slices.Clone(roots)
	for _, id := range ids {
		messages = append(messages, replies[id]...)
	}
	messages = conversationMessages(messages)
	targets := make([]refs.Target, 0, len(messages))
	for _, message := range messages {
		target := refs.Target{Kind: graphstore.KindMessage, ID: message.ID}
		if _, entered := b.nodes[target]; entered {
			continue
		}
		b.nodes[target] = &issueTreeCandidate{
			node:    model.IssueTreeNode{Kind: target.Kind, ID: target.ID, Supertag: graphstore.KindMessage, Text: message.Body, Attributes: map[string]string{}},
			sibling: treeSibling{class: treeClassConversation, madeAt: message.CreatedAt, band: treeNoBand},
		}
		b.recordReply(target, treeMessageParent(message, b.issue), true, message.RepliesToBlock)
		targets = append(targets, target)
	}
	return targets, nil
}

// addComments enters each comment of the comment page, its body as its text, and answers them,
// whose node facts and parents resolveItems reads.
func (b *issueTreeBuilder) addComments(comments []model.Comment) []refs.Target {
	targets := make([]refs.Target, 0, len(comments))
	for _, comment := range comments {
		target := refs.Target{Kind: graphstore.KindComment, ID: comment.ID}
		b.nodes[target] = &issueTreeCandidate{
			node:    model.IssueTreeNode{Kind: target.Kind, ID: target.ID, Supertag: graphstore.KindComment, Text: comment.Body, Attributes: map[string]string{}},
			sibling: treeSibling{class: treeClassConversation, madeAt: comment.CreatedAt, band: treeNoBand},
		}
		targets = append(targets, target)
	}
	return targets
}

// resolveItems reads the node of each of items, the issue's own among them on the first comment
// page, through the visibility predicate (refs.Nodes): its author, state and visibility, when it
// was made and a post's marks. A comment and a message stand under the parent the tree's own rule
// names (treeCommentParent, treeMessageParent), and a comment that names none under its loader's
// parent, its document, else its issue (refs' loadCommentNodes); an ask under its document, else
// its issue (loadAskNodes), which an ask of a block keeps from its block's placement. An item the
// reader may not see, and an ask whose node is gone, is taken out of the tree, and a node under it
// stands under the node above it (hide).
func (b *issueTreeBuilder) resolveItems(items []refs.Target) error {
	if len(items) == 0 {
		return nil
	}
	resolved, err := refs.Nodes(b.ctx, b.s.deps.Store.Pool, b.who, items)
	if err != nil {
		return fmt.Errorf("read the nodes of %s: %w", b.key, err)
	}
	for _, target := range items {
		candidate := b.nodes[target]
		if candidate == nil {
			continue
		}
		node, found := resolved[target]
		if parent, chosen := b.replied[target]; chosen {
			// Kept for a hidden item too, so a node under it climbs to this parent.
			candidate.parent = parent
		} else if found && (target.Kind == graphstore.KindComment || target.Kind == graphstore.KindMessage) {
			if candidate.parent, err = b.storeParent(node.Parent); err != nil {
				return err
			}
		}
		if !found {
			b.hide(target)
			continue
		}
		switch target.Kind {
		case graphstore.KindAsk:
			if candidate.parent == (refs.Target{}) {
				if candidate.parent, err = b.storeParent(node.Parent); err != nil {
					return err
				}
			}
			if node.MadeAt != nil {
				candidate.sibling.madeAt = *node.MadeAt
			}
			if node.State == graphstore.StateGone {
				b.hide(target)
				continue
			}
		}
		candidate.node.Author = participantsOrEmpty(node.MadeBy)
		candidate.node.MadeAt = node.MadeAt
		candidate.node.State, candidate.node.Visibility = node.State, node.Visibility
		candidate.node.EditedAt, candidate.node.DeletedAt, candidate.node.DeletedBy = node.EditedAt, node.DeletedAt, node.DeletedBy
	}
	return nil
}

// storeParent is the node parent names as the store keys it: an item's block by its item's block
// kind (refs.ItemKind.BlockKind) and a document by its ref_key, read where the issue's list does
// not hold it. A parent that names nothing is the issue.
func (b *issueTreeBuilder) storeParent(parent *model.NodeParent) (refs.Target, error) {
	switch {
	case parent == nil:
		return b.issue, nil
	case parent.Kind == refs.BlockNodeKind:
		if kind, _, _, ok := refs.ParseItemBlockNode(parent.ID); ok {
			return refs.Target{Kind: kind.BlockKind(), ID: parent.ID}, nil
		}
	case parent.Kind == graphstore.KindArtifact:
		refKey, held := b.refKeys[parent.ID]
		if !held {
			var stored *string
			err := b.s.deps.Store.Pool.QueryRow(b.ctx, `select a.ref_key from artifacts a where a.id = $1::uuid`, parent.ID).Scan(&stored)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return refs.Target{}, fmt.Errorf("read the document %s a node of %s names: %w", parent.ID, b.key, err)
			}
			refKey = deref(stored)
			b.refKeys[parent.ID] = refKey
		}
		if refKey == "" {
			return b.issue, nil
		}
		return refs.Target{Kind: graphstore.KindArtifact, ID: refKey}, nil
	}
	return refs.Target{Kind: parent.Kind, ID: parent.ID}, nil
}

// lift is the node above target, a parent the read holds no node of and no context node of: the
// node a hidden node's source placed it under (hide), an item's block's item, and for anything
// else the issue.
func (b *issueTreeBuilder) lift(target refs.Target) refs.Target {
	if above, hidden := b.above[target]; hidden && above != (refs.Target{}) {
		return above
	}
	if kind, itemID, _, ok := refs.ParseItemBlockNode(target.ID); ok && target.Kind == kind.BlockKind() {
		return refs.Target{Kind: string(kind), ID: itemID}
	}
	return b.issue
}

// resolveContexts follows missing parents in batches. A visible node ends the climb; a hidden
// or gone node contributes only its parent identity to the next internal step, never an output
// marker or count. A comment's or a message's parent is the tree's own (replied), another node's
// its canonical loader parent, and stored part_of follows when no loader can resolve it. A node
// the page answers as context (a comment on returned text) reads no parent: context nodes do not
// recursively import their own context.
func (b *issueTreeBuilder) resolveContexts() error {
	var frontier []refs.Target
	for target, candidate := range b.nodes {
		if target != b.issue && candidate.node.Role != treeRoleContext {
			frontier = append(frontier, candidate.parent)
		}
	}
	seen := map[refs.Target]bool{}
	for len(frontier) != 0 {
		var targets []refs.Target
		for _, target := range frontier {
			_, context := b.contexts[target]
			if _, tree := b.nodes[target]; tree || context || seen[target] || target == (refs.Target{}) {
				continue
			}
			seen[target] = true
			targets = append(targets, target)
		}
		if len(targets) == 0 {
			break
		}
		resolved, err := refs.ExcerptedNodes(b.ctx, b.s.deps.Store.Pool, b.who, targets, b.s.deps.Origins)
		if err != nil {
			return fmt.Errorf("read the context of %s: %w", b.key, err)
		}
		frontier = nil
		for _, target := range targets {
			excerpted, found := resolved[target]
			if found && excerpted.Node.State != graphstore.StateGone {
				node := treeContextNode(target, excerpted)
				node.State = cmp.Or(node.State, graphstore.StateLive)
				node.Visibility = cmp.Or(node.Visibility, graphstore.VisibilityProject)
				node.EditedAt, node.DeletedAt, node.DeletedBy = excerpted.Node.EditedAt, excerpted.Node.DeletedAt, excerpted.Node.DeletedBy
				b.contexts[target] = node
				continue
			}
			if _, known := b.above[target]; !known {
				if parent, chosen := b.replied[target]; chosen {
					b.above[target] = parent
				} else if found && excerpted.Node.Parent != nil {
					parent, err := b.storeParent(excerpted.Node.Parent)
					if err != nil {
						return err
					}
					b.above[target] = parent
				} else {
					tuples, err := graphstore.CurrentOut(b.ctx, b.s.deps.Store.Pool, refs.StoredKindOf(target.Kind), target.ID, []string{graphstore.TuplePartOf})
					if err != nil {
						return err
					}
					var newest int64
					for _, tuple := range tuples {
						if tuple.Seq > newest {
							newest = tuple.Seq
							b.above[target] = refs.Target{Kind: tuple.ToKind, ID: tuple.ToID}
						}
					}
				}
			}
			if target != b.issue {
				frontier = append(frontier, b.lift(target))
			}
		}
	}
	return nil
}

// treeContextNode builds the fields shared by parent context and tuple-import context.
// Parent context applies its defaults and post marks separately.
func treeContextNode(target refs.Target, excerpted refs.ExcerptedNode) model.IssueTreeNode {
	node := model.IssueTreeNode{
		Kind: target.Kind, ID: target.ID, Supertag: target.Kind, Role: treeRoleContext,
		Author: participantsOrEmpty(excerpted.Node.MadeBy), MadeAt: excerpted.Node.MadeAt,
		State: excerpted.Node.State, Visibility: excerpted.Node.Visibility, Attributes: map[string]string{},
	}
	if excerpted.Excerpt != nil {
		node.Text = excerpted.Excerpt.Text
	}
	if excerpted.Whole != "" {
		node.Text = excerpted.Whole
	}
	return node
}

// resolveReplyBlocks reads, through the visibility predicate (refs.Nodes), the block each tree
// reply of the page names (replyBlocks), and keeps it as the reply's pointer (pointers) where the
// reader may see both the item it is a block of - the reply's parent - and the block itself, and
// the block is not gone. A pointer to anything else would answer something of a hidden node.
func (b *issueTreeBuilder) resolveReplyBlocks() error {
	blocks := map[refs.Target]refs.Target{}
	var targets []refs.Target
	for target, candidate := range b.nodes {
		id, named := b.replyBlocks[target]
		if !named || candidate.node.Role == treeRoleContext {
			continue
		}
		kind, itemID, _, ok := refs.ParseItemBlockNode(id)
		if !ok {
			continue
		}
		item := refs.Target{Kind: string(kind), ID: itemID}
		_, tree := b.nodes[item]
		_, context := b.contexts[item]
		if !tree && !context {
			continue
		}
		block := refs.Target{Kind: kind.BlockKind(), ID: id}
		blocks[target] = block
		targets = append(targets, block)
	}
	if len(targets) == 0 {
		return nil
	}
	resolved, err := refs.Nodes(b.ctx, b.s.deps.Store.Pool, b.who, targets)
	if err != nil {
		return fmt.Errorf("read the blocks the replies of %s name: %w", b.key, err)
	}
	for target, block := range blocks {
		if node, found := resolved[block]; found && node.State != graphstore.StateGone {
			b.pointers[target] = &model.IssueTreeEnd{Kind: block.Kind, ID: block.ID}
		}
	}
	return nil
}

// standing is the node a node whose source names parent stands under: parent where the tree holds
// it or the reader may see it as context, else the nearest node above it that is (lift), so
// nothing of a node the reader may not see is answered.
func (b *issueTreeBuilder) standing(parent refs.Target) refs.Target {
	var visited map[refs.Target]bool
	for !visited[parent] {
		if _, held := b.nodes[parent]; held {
			return parent
		}
		if _, context := b.contexts[parent]; context {
			return parent
		}
		if parent == b.issue {
			break
		}
		// Only a lift past a parent the read holds no node of needs the cycle guard.
		if visited == nil {
			visited = map[refs.Target]bool{}
		}
		visited[parent] = true
		parent = b.lift(parent)
	}
	return b.issue
}

// walk orders the candidates into the walk: the issue's own node first where the comment page
// holds it, then each node before its children (compareTreeSiblings). A node whose parent is a
// context node, or none the reader may see, stands among the issue's children, or among the walk's
// roots on a later comment page, and keeps that parent as its own.
func (b *issueTreeBuilder) walk() *issueTreeWalk {
	children := map[refs.Target][]*issueTreeCandidate{}
	parents := make(map[refs.Target]refs.Target, len(b.nodes))
	var roots []*issueTreeCandidate
	for target, candidate := range b.nodes {
		if target == b.issue {
			continue
		}
		parent := b.standing(candidate.parent)
		parents[target] = parent
		under := parent
		if _, held := b.nodes[parent]; !held {
			under = b.issue
		}
		if _, held := b.nodes[under]; held {
			children[under] = append(children[under], candidate)
		} else {
			roots = append(roots, candidate)
		}
	}
	for _, siblings := range children {
		slices.SortFunc(siblings, compareTreeSiblings)
	}
	slices.SortFunc(roots, compareTreeSiblings)
	walk := &issueTreeWalk{
		key: b.key, documents: b.documents, first: b.first, sources: b.sources, counts: b.evidence.filterCounts,
		contexts: map[refs.Target]model.IssueTreeNode{}, contextTuples: map[refs.Target][]model.IssueTreeTuple{},
		at: make(map[refs.Target]int, len(b.nodes)),
	}
	if b.first {
		walk.listed = b.listed
	}
	taken := make(map[refs.Target]bool, len(b.nodes))
	var take func(candidate *issueTreeCandidate)
	take = func(candidate *issueTreeCandidate) {
		target := refs.Target{Kind: candidate.node.Kind, ID: candidate.node.ID}
		if taken[target] {
			return
		}
		taken[target] = true
		node := candidate.node
		if node.Role == "" {
			node.Role = treeRoleTree
		}
		parent, standsUnder := parents[target]
		var names []refs.Target
		for _, context := range b.evidence.names[target] {
			if named, held := b.contexts[context]; held {
				names = append(names, context)
				walk.contexts[context] = named
			}
		}
		if _, held := b.nodes[parent]; standsUnder && !held {
			// A parent the read holds no tree node of is a context node, which standing
			// answers only where the reader may see it: the issue it falls back to on a later
			// comment page is one, and is answered as none where nothing answered it. A node the
			// page answers as context names none: context never imports context.
			if named, seen := b.contexts[parent]; seen && node.Role != treeRoleContext {
				names = append(names, parent)
				walk.contexts[parent] = named
			} else {
				parent, standsUnder = refs.Target{}, false
			}
		}
		placedContext := b.evidence.placed(target)
		_, heldParent := b.nodes[parent]
		if standsUnder && (node.Role != treeRoleContext || placedContext && heldParent) {
			node.Parent = b.parentOf(parent)
			node.RepliesToBlock = b.pointers[target]
		}
		walk.at[target] = len(walk.nodes)
		walk.nodes = append(walk.nodes, node)
		walk.names = append(walk.names, names)
		for _, child := range children[target] {
			take(child)
		}
	}
	if issue, held := b.nodes[b.issue]; held {
		take(issue)
	}
	for _, root := range roots {
		take(root)
	}
	return walk
}

// parentOf names parent as a node of the answer names the node it stands under.
func (b *issueTreeBuilder) parentOf(parent refs.Target) *model.IssueTreeParent {
	named := &model.IssueTreeParent{Kind: parent.Kind, ID: parent.ID, Supertag: parent.Kind}
	if candidate, held := b.nodes[parent]; held {
		named.Supertag, named.FirstLine = candidate.node.Supertag, treeFirstLine(candidate.node.Text)
		named.Issue = candidate.node.Issue
	} else if context, held := b.contexts[parent]; held {
		named.Supertag, named.FirstLine = context.Supertag, treeFirstLine(context.Text)
		named.Issue = context.Issue
	}
	return named
}

// issueTreeTuplesStatement reads the current asserted relations out of named nodes. Values are
// attributes, not node endpoints. No relation kind is excluded.
var issueTreeTuplesStatement = `select ` + graphstore.AddressKindSQL(`newest.from_kind`, `newest.from_id`) + `, newest.from_id, newest.kind, ` + graphstore.AddressKindSQL(`newest.to_kind`, `newest.to_id`) + `, newest.to_id from (
		` + graphstore.CurrentTupleRead(`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id`,
	`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.asserted`,
	`(t.from_kind, t.from_id) in (select n.kind, n.id from unnest($1::text[], $2::text[]) as n (kind, id))
			and t.to_kind <> '`+graphstore.KindValue+`'`) + `
	) newest
	where newest.asserted
	order by newest.from_kind, newest.from_id, newest.kind, newest.to_kind, newest.to_id`

// readTuples imports one level of tree context: deciders, lens kinds, constraints and
// changed-by runs of the walk's tree nodes. It never imports context reached from another context
// node, nor from a node the page answers as context. It then retains every stored relation whose
// endpoints the read holds; a node the page answers as context keeps only those to the walk's
// nodes, so it names no context either.
func (b *issueTreeBuilder) readTuples(walk *issueTreeWalk) error {
	kinds := make([]string, 0, len(walk.nodes)+len(walk.contexts))
	ids := make([]string, 0, cap(kinds))
	for _, node := range walk.nodes {
		kinds, ids = append(kinds, refs.StoredKindOf(node.Kind)), append(ids, node.ID)
	}
	for context := range walk.contexts {
		kinds, ids = append(kinds, refs.StoredKindOf(context.Kind)), append(ids, context.ID)
	}
	walk.tuples = make([][]model.IssueTreeTuple, len(walk.nodes))
	// tree answers whether target is a node of the walk that stands in the tree, not as context.
	tree := func(target refs.Target) bool {
		at, held := walk.at[target]
		return held && walk.nodes[at].Role != treeRoleContext
	}
	// Compulsory requirement context is selected by the view itself, not recursively imported
	// from another context. It carries its own fixed constraints on the same first-reference page.
	imports := func(target refs.Target) bool {
		_, held := walk.at[target]
		return held && (tree(target) ||
			b.selection.view == treeViewVerification && (b.evidence.requirements[target] || b.evidence.served[target]) ||
			b.selection.view == treeViewSpec && b.evidence.specContext[target])
	}
	if len(kinds) == 0 {
		return nil
	}
	read := func(kinds, ids []string) ([]model.IssueTreeTuple, error) {
		rows, err := b.s.deps.Store.Pool.Query(b.ctx, issueTreeTuplesStatement, kinds, ids)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var tuples []model.IssueTreeTuple
		for rows.Next() {
			var tuple model.IssueTreeTuple
			if err := rows.Scan(&tuple.From.Kind, &tuple.From.ID, &tuple.Kind, &tuple.To.Kind, &tuple.To.ID); err != nil {
				return nil, err
			}
			tuples = append(tuples, tuple)
		}
		return tuples, rows.Err()
	}
	tuples, err := read(kinds, ids)
	if err != nil {
		return fmt.Errorf("read the relations of the tree of %s: %w", b.key, err)
	}
	wanted := map[refs.Target]bool{}
	for _, tuple := range tuples {
		from := refs.Target{Kind: tuple.From.Kind, ID: tuple.From.ID}
		if !imports(from) {
			continue
		}
		to := refs.Target{Kind: tuple.To.Kind, ID: tuple.To.ID}
		_, held := walk.at[to]
		_, context := walk.contexts[to]
		if held || context {
			continue
		}
		switch {
		case tuple.Kind == graphstore.TupleDecidedBy && (to.Kind == graphstore.KindPerson || to.Kind == graphstore.KindSession),
			tuple.Kind == graphstore.TupleHasKind && to.Kind == graphstore.KindLensKind,
			tuple.Kind == graphstore.TupleConstrainedBy && to.Kind == graphstore.KindConstraint,
			tuple.Kind == graphstore.TupleChangedByRun && to.Kind == graphstore.KindInteraction:
			wanted[to] = true
		}
	}
	targets := make([]refs.Target, 0, len(wanted))
	for target := range wanted {
		targets = append(targets, target)
	}
	if len(targets) > 0 {
		resolved, err := refs.ExcerptedNodes(b.ctx, b.s.deps.Store.Pool, b.who, targets, b.s.deps.Origins)
		if err != nil {
			return err
		}
		var extraKinds, extraIDs []string
		for target, resolved := range resolved {
			if resolved.Node.State == graphstore.StateGone {
				continue
			}
			walk.contexts[target] = treeContextNode(target, resolved)
			extraKinds, extraIDs = append(extraKinds, target.Kind), append(extraIDs, target.ID)
		}
		if len(extraKinds) > 0 {
			extra, err := read(extraKinds, extraIDs)
			if err != nil {
				return err
			}
			tuples = append(tuples, extra...)
		}
	}
	for _, tuple := range tuples {
		from, to := refs.Target{Kind: tuple.From.Kind, ID: tuple.From.ID}, refs.Target{Kind: tuple.To.Kind, ID: tuple.To.ID}
		_, toWalk := walk.at[to]
		_, toContext := walk.contexts[to]
		if !toWalk && !toContext {
			continue
		}
		at, fromWalk := walk.at[from]
		switch {
		case imports(from):
			walk.tuples[at] = append(walk.tuples[at], tuple)
			if toContext && !slices.Contains(walk.names[at], to) {
				walk.names[at] = append(walk.names[at], to)
			}
		case fromWalk:
			if toWalk {
				walk.tuples[at] = append(walk.tuples[at], tuple)
			}
		default:
			walk.contextTuples[from] = append(walk.contextTuples[from], tuple)
		}
	}
	return nil
}

// treeFirstLine is the first line of a node's words that says something: past a typed block's
// opening line, its first line that is not blank, its leading space and Markdown marks trimmed. It
// reads the words a line at a time and stops at that line.
func treeFirstLine(text string) string {
	for opening := true; ; opening = false {
		line, rest, more := strings.Cut(text, "\n")
		text = rest
		line = strings.TrimSpace(line)
		switch {
		case opening && strings.HasPrefix(line, ":::"), line == "", strings.Trim(line, ":") == "":
		default:
			return strings.TrimSpace(strings.TrimLeft(line, "#>-*+ "))
		}
		if !more {
			return ""
		}
	}
}

// issueTreeValuesStatement reads attributes through the same node visibility predicate used by
// the node loaders. It is fixed SQL; only source identities and the reader are bound per request.
var issueTreeValuesStatement = `select n.position, g.supertag, coalesce(g.attributes, '{}'::jsonb),
	coalesce((select jsonb_object_agg(v.kind, v.to_id) from (
		` + graphstore.CurrentTupleRead(`t.kind`, `t.kind, t.to_id, t.asserted`,
	`t.from_kind = n.kind and t.from_id = n.id and t.to_kind = '`+graphstore.KindValue+`'
			and t.kind <> 'text'`) + `
	) v where v.asserted), '{}'::jsonb)
	from unnest($1::text[], $2::text[]) with ordinality as n (kind, id, position)
	left join graph_nodes g on g.kind = n.kind and g.id = n.id
	where ` + refs.VisibleNode(`n.kind`, `n.id`, `$3`)

// readValues retains current stored attribute values as strings.
// The text and rank have their own places in the response. Parsed block attributes remain
// available when a document still owes its block index.
func (b *issueTreeBuilder) readValues(walk *issueTreeWalk) error {
	targets := make([]refs.Target, 0, len(walk.nodes)+len(walk.contexts))
	for _, node := range walk.nodes {
		targets = append(targets, refs.Target{Kind: node.Kind, ID: node.ID})
	}
	contexts := walk.contextOrder()
	targets = append(targets, contexts...)
	if len(targets) == 0 {
		return nil
	}
	kinds, ids := make([]string, len(targets)), make([]string, len(targets))
	for index, target := range targets {
		kinds[index], ids[index] = refs.StoredKindOf(target.Kind), target.ID
	}
	rows, err := b.s.deps.Store.Pool.Query(b.ctx, issueTreeValuesStatement, pgx.QueryExecModeDescribeExec, kinds, ids, refs.VisibilityArg(b.who))
	if err != nil {
		return fmt.Errorf("read tree attributes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var position int
		var supertag *string
		var attributes, values []byte
		if err := rows.Scan(&position, &supertag, &attributes, &values); err != nil {
			return err
		}
		var node *model.IssueTreeNode
		if position <= len(walk.nodes) {
			node = &walk.nodes[position-1]
		} else {
			context := walk.contexts[targets[position-1]]
			node = &context
		}
		set := func(name, value string) {
			switch name {
			case "text":
			case "rank":
				node.Rank = new(value)
			default:
				node.Attributes[name] = value
			}
		}
		if len(attributes) > len("{}") {
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(attributes, &raw); err != nil {
				return err
			}
			for name, value := range raw {
				var text string
				if err := json.Unmarshal(value, &text); err != nil {
					text = string(value)
				}
				set(name, text)
			}
		}
		if len(values) > len("{}") {
			var stated map[string]string
			if err := json.Unmarshal(values, &stated); err != nil {
				return err
			}
			for name, value := range stated {
				set(name, value)
			}
		}
		if node.Kind == graphstore.KindLensBlock && supertag != nil {
			node.Supertag = *supertag
		}
		if position > len(walk.nodes) {
			if supertag != nil {
				node.Supertag = *supertag
			}
			walk.contexts[targets[position-1]] = *node
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for index := range walk.nodes {
		parent := walk.nodes[index].Parent
		if parent == nil {
			continue
		}
		if context, held := walk.contexts[refs.Target{Kind: parent.Kind, ID: parent.ID}]; held {
			parent.Supertag, parent.FirstLine = context.Supertag, treeFirstLine(context.Text)
		} else if at, held := walk.at[refs.Target{Kind: parent.Kind, ID: parent.ID}]; held {
			parent.Supertag, parent.FirstLine = walk.nodes[at].Supertag, treeFirstLine(walk.nodes[at].Text)
		}
	}
	return nil
}
