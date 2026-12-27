package api

// written (writeNodeState, refuseDeletedStandingDocument), as the pointer route's write out of

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	codeStateNotWritable   = "NODE_STATE_NOT_WRITABLE"
	codeNodeGone           = "NODE_GONE"
	codeNotProposed        = "NODE_NOT_PROPOSED"
	codeSettleNotPermitted = "SETTLE_NOT_PERMITTED"
	codeStateNotPermitted  = "STATE_NOT_PERMITTED"
	codeAskHoldsState      = "ASK_HOLDS_STATE"
)

func nodeGone(kind, address string) error {
	if slices.Contains(refs.StandingKinds(), kind) {
		return errorf(apicode.NodeGone, "the %s %s is gone, and gone is final: no write writes on it", kind, address)
	}
	return errorf(apicode.NodeGone, "the %s %s is gone: no write writes on it", kind, address)
}

func goneNotPermitted(target stateTarget) error {
	return errorf(apicode.StateNotPermitted,
		"this credential may not move the %s %s to gone: a person alone takes a lens, a finding, a risk or a constraint to gone, with everything that stands under it, and its author marks it overtaken instead",
		target.kind, target.address)
}

func itemBlockRefusal(target stateTarget, asked string) error {
	item, _, _, isItemBlock := refs.ParseItemBlockNode(target.end.id)
	if !isItemBlock || item.BlockKind() != target.end.kind {
		return nil
	}
	return errorf(apicode.NodeStateNotWritable,
		"the %s %s is %s and takes no %s: the store keeps no node of a block of an ask, a comment or a message, so every read answers such a block live and no write stores its state",
		target.kind, target.address, graphstore.StateLive, asked)
}

type stateTarget struct {
	kind, address string
	end           storedEnd
}

const askBlockQuery = `
	select artifact_id::text, block_id from document_blocks
	where node_kind = $1 and node_address = $2 and type = any($3)`

func askHoldsState(ctx context.Context, q store.Queryer, who model.Actor, target stateTarget, cache *refs.QuestionBlocksCache) error {
	if graphstore.AddressKind(target.end.kind, target.end.id) != refs.BlockNodeKind {
		return nil
	}
	var document, blockID string
	err := q.QueryRow(ctx, askBlockQuery, target.end.kind, target.end.id, pmdoc.WaitingTypes()).Scan(&document, &blockID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the ask block %s %s: %w", target.end.kind, target.end.id, err)
	}
	questions, err := refs.QuestionMap(ctx, q, who, document, cache)
	if err != nil {
		return fmt.Errorf("read the ask of the block %s %s: %w", target.end.kind, target.end.id, err)
	}
	if questions.HasPendingCopies() {
		if questions, err = refs.QuestionMapCopies(ctx, q, who, questions); err != nil {
			return fmt.Errorf("read the copied ask of the block %s %s: %w", target.end.kind, target.end.id, err)
		}
	}
	ask, held := questions.Questions[blockID]
	if !held {
		return errorf(apicode.AskHoldsState,
			"the %s %s is an :::ask block, and an ask holds the question's state, not the block: no ask holds this question yet, so nothing was written",
			target.kind, target.address)
	}
	return errorf(apicode.AskHoldsState,
		"the %s %s is an :::ask block: the ask %s holds the question's state. Write the state on the ask. Nothing was written.",
		target.kind, target.address, refs.AskRef(ask))
}

func resultRefusal(target stateTarget, held, asked string) error {
	if target.kind != refs.ResultNodeKind {
		return nil
	}
	return errorf(apicode.NodeStateNotWritable,
		"the %s %s is %s and takes no %s: a recorded result is immutable, and only its retraction route changes its standing",
		target.kind, target.address, held, asked)
}

var goneNodeUnderIssueQuery = `
	select true from graph_nodes held
	where held.kind = $1 and held.id = $2
	  and ` + refs.GoneStandingIssueSQL(`held.kind`, `held.id`) + ` = $3
	  and ` + refs.VisibleGoneRow("held", "$4")

func findWrittenNode(ctx context.Context, q store.Queryer, who model.Actor, key, id string) (model.GraphNode, storedEnd, error) {
	node, end, err := findEndUnderIssue(ctx, q, who, key, id)
	var refusal *apiError
	if err == nil || !errors.As(err, &refusal) || refusal.code.V1Status() != http.StatusNotFound {
		return node, end, err
	}
	kind, address, ok := decodeNodeAddress(id)
	if !ok {
		return model.GraphNode{}, storedEnd{}, err
	}
	stored := storedEnd{kind: kind, id: address}.stored()
	var gone bool
	readErr := q.QueryRow(ctx, goneNodeUnderIssueQuery, stored.kind, stored.id, key, refs.VisibilityArg(who)).Scan(&gone)
	if errors.Is(readErr, pgx.ErrNoRows) {
		return model.GraphNode{}, storedEnd{}, err
	}
	if readErr != nil {
		return model.GraphNode{}, storedEnd{}, fmt.Errorf("read whether %s %s is gone under %s: %w", stored.kind, stored.id, key, readErr)
	}
	return model.GraphNode{}, storedEnd{}, nodeGone(kind, id)
}

type nodeStateWritten struct {
	Node     reasoningEnd `json:"node"`
	Previous string       `json:"previous" enum:"live,gone,proposed,settled,overtaken"`
}

func stateWritten(target stateTarget, node graphstore.Node, previous string) nodeStateWritten {
	return nodeStateWritten{
		Node:     reasoningEnd{Address: target.address, Kind: target.kind, State: node.State, Visibility: node.Visibility},
		Previous: previous,
	}
}

type nodeStateRule struct {
	refused  func(target stateTarget, stored graphstore.Node, proving model.Actor) error
	unheld   func(target stateTarget) error
	revision *string
}

// statePlanAttempts counts the initial transaction and any replanned attempts.
const statePlanAttempts = 3

// What the write planned changed in every attempt; no partial write may commit.
var errStateContended error = &apiError{
	code: apicode.StateContended, retryAfter: 1,
	message: "the nodes the write planned kept changing across the server's attempts. Nothing was written. Read them again. Retry under a new Idempotency-Key.",
}

// replanned runs attempt, each call in a transaction of its own that commits or rolls back before
// it returns, until a call answers anything but a changed plan (graphstore.ErrStatePlanChanged), up
// to statePlanAttempts calls in all. When every call met a changed plan it answers
// errStateContended: 409 STATE_CONTENDED with Retry-After: 1 and nothing written. The state route,
// the document removal and the pre-mortem conversion replan through it.
func replanned[T any](attempt func() (T, error)) (T, error) {
	for range statePlanAttempts {
		result, err := attempt()
		if !errors.Is(err, graphstore.ErrStatePlanChanged) {
			return result, err
		}
	}
	var none T
	return none, errStateContended
}

// rule, and the refusal stores nothing either. A changed subtree rolls back the whole attempt and
// replans in a fresh transaction, up to statePlanAttempts total attempts, before answering 409
// STATE_CONTENDED.
func (s *server) writeNodeStateAs(w http.ResponseWriter, r *http.Request, supplied *model.Actor, asked string, rule nodeStateRule) {
	proving, resolved, ok := s.resolveCaller(w, r)
	if !ok {
		return
	}
	var writer model.Actor
	if asked == graphstore.StateSettled && approveOnlyRequest(resolved) && graphstore.MaySettleConversationNode(proving) {
		writer = personActor(proving, proving.Credential.Session)
	} else if proving.Credential.Holds(model.ScopePerson) {
		writer, ok = s.actingPerson(w, resolved)
	} else {
		writer, ok = s.requireActor(w, resolved, supplied)
	}
	if !ok {
		return
	}
	if err := graphstore.CheckAttributeValue(graphstore.AttributeState, asked); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx, key, id := r.Context(), r.PathValue("key"), r.PathValue("id")
	result, err := replanned(func() (nodeStateWritten, error) {
		return s.writeNodeStateAttempt(ctx, proving, writer, key, id, asked, rule)
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, result)
}

// writeNodeStateAttempt owns one transaction and returns only after it commits or
// rolls back. It writes no response, so a changed plan can be retried by its caller.
// It takes the issue's owner lock (store.LockOwner) before it reads any node: the store's
// lock order on api/inbox_read.go's markInboxReadThreads puts that lock before every row of
// the store, so the attempt never waits for it while it holds a lock on a graph table. The
// lock is taken whether or not a row holds the key, so an issue nobody holds is still
// findWrittenNode's 404, and writeNodeState's own lockIssueOwner returns at once under it.
// Each attempt takes the lock in its own transaction, whose commit or rollback lets it go.
func (s *server) writeNodeStateAttempt(ctx context.Context, proving, writer model.Actor, key, id, asked string, rule nodeStateRule) (nodeStateWritten, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return nodeStateWritten{}, err
	}
	defer tx.Rollback(ctx)
	if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(writer)); err != nil {
		return nodeStateWritten{}, err
	}
	if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
		return nodeStateWritten{}, err
	}
	at, err := transactionNow(ctx, tx)
	if err != nil {
		return nodeStateWritten{}, err
	}
	reader := proving.Recorded()
	kind, _, _ := decodeNodeAddress(id)
	typed := graphstore.IsConversationNode(kind)
	var project, status string
	if typed {
		err := tx.QueryRow(ctx, `select project_key,status from issues where key=$1`, key).Scan(&project, &status)
		if errors.Is(err, pgx.ErrNoRows) {
			return nodeStateWritten{}, errorf(apicode.IssueNotFound, "issue not found")
		}
		if err != nil {
			return nodeStateWritten{}, err
		}
		if err := store.LockOwnersShared(ctx, tx, store.ProjectOwner(project)); err != nil {
			return nodeStateWritten{}, err
		}
		viewer, err := access.Resolve(ctx, tx, proving)
		if err != nil {
			return nodeStateWritten{}, err
		}
		if !viewerReads(viewer, project) {
			return nodeStateWritten{}, errorf(apicode.IssueNotFound, "issue not found")
		}
		reader.Viewer = &viewer
	}
	found, end, err := findWrittenNode(ctx, tx, reader, key, id)
	if err != nil {
		return nodeStateWritten{}, err
	}
	target := stateTarget{kind: found.Kind, address: cmp.Or(found.Ref, id), end: end.stored()}
	if typed {
		writer.Credential = proving.Credential
		if status == "done" {
			return nodeStateWritten{}, errorf(apicode.IssueClosed, "issue %s is done", key)
		}
		if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
			batch.RegisterGraphNode(target.end.kind, target.end.id)
			batch.Queue("hold the reviewed conversation node", `select 1`)
			return nil
		}); err != nil {
			return nodeStateWritten{}, err
		}
		viewer, err := access.Resolve(ctx, tx, proving)
		if err != nil {
			return nodeStateWritten{}, err
		}
		if !viewerReads(viewer, project) {
			return nodeStateWritten{}, errorf(apicode.IssueNotFound, "issue not found")
		}
		if rule.revision != nil {
			revision, err := graphstore.NodeRevision(ctx, tx, target.end.kind, target.end.id)
			if err != nil {
				return nodeStateWritten{}, err
			}
			if *rule.revision != revision {
				return nodeStateWritten{}, errorf(apicode.NodeChanged, "%s changed since that revision; current revision %s", target.address, revision)
			}
		}
	}
	if err := resultRefusal(target, found.State, asked); err != nil {
		return nodeStateWritten{}, err
	}
	if err := askHoldsState(ctx, tx, reader, target, s.questionBlocksCache); err != nil {
		return nodeStateWritten{}, err
	}
	node, previous, err := writeNodeState(ctx, tx, nodeStateWrite{
		issue: key, target: target, state: asked, who: writer, at: at,
		allowed: func(stored graphstore.Node) error { return rule.refused(target, stored, proving) },
	})
	if errors.Is(err, errNodeNotHeld) {
		err = rule.unheld(target)
	}
	if err != nil {
		return nodeStateWritten{}, err
	}
	if err := s.commitConversationChange(ctx, tx, writer, key, typed && previous != node.State); err != nil {
		return nodeStateWritten{}, err
	}
	return stateWritten(target, node, previous), nil
}

type nodeStateInput struct {
	Actor    *model.Actor `json:"actor"`
	State    string       `json:"state" required:"true" enum:"live,gone,proposed,overtaken"`
	Revision *string      `json:"revision,omitempty"`
}

func stateRefusal(target stateTarget, held, asked string) error {
	refused := func(why string) error {
		return errorf(apicode.NodeStateNotWritable, "the %s %s is %s and takes no %s here: %s",
			target.kind, target.address, held, asked, why)
	}
	switch {
	case asked == graphstore.StateSettled:
		return refused("a proposed node is settled by POST /api/v1/issues/{key}/nodes/{id}/settle alone")
	case graphstore.IsConversationNode(target.kind) && asked != graphstore.StateProposed:
		return refused("use the conversation node operations to edit or delete this node")
	case asked == graphstore.StateGone && !slices.Contains(refs.StandingKinds(), target.kind):
		return refused("a document's own write removes its block and its own routes take out an issue, a document, an ask, " +
			"a comment or a message, so this route writes gone only on a lens, a finding, a risk or a constraint")
	}
	return nil
}

// nothing is written either (refuseDeletedStandingDocument). The node's kind
func (s *server) writeNodeStateRoute(w http.ResponseWriter, r *http.Request) {
	var input nodeStateInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeNodeStateAs(w, r, input.Actor, input.State, nodeStateRule{
		revision: input.Revision,
		refused: func(target stateTarget, stored graphstore.Node, proving model.Actor) error {
			if err := stateRefusal(target, stored.State, input.State); err != nil {
				return err
			}
			if input.State == graphstore.StateGone {
				if !proving.Credential.Holds(model.ScopePerson) {
					return goneNotPermitted(target)
				}
				return nil
			}
			if takesTheSettleRule(stored.State, input.State) && !maySettle(target.kind, proving, stored.MadeBy) {
				return errorf(apicode.StateNotPermitted,
					"this credential may not move the %s %s from %s to %s: a person makes any move into or out of proposed or settled, and any other caller only on a node whose author is the author this credential proves",
					target.kind, target.address, stored.State, input.State)
			}
			return nil
		},
		unheld: func(target stateTarget) error {
			if err := stateRefusal(target, graphstore.StateLive, input.State); err != nil {
				return err
			}
			if err := itemBlockRefusal(target, input.State); err != nil {
				return err
			}
			return errorf(apicode.NodeStateNotWritable,
				"the %s %s is %s and takes no %s yet: the store holds no row of it, which envoy-dispatch backfill-graph-store writes",
				target.kind, target.address, graphstore.StateLive, input.State)
		},
	})
}

func takesTheSettleRule(held, asked string) bool {
	return held != asked && (held == graphstore.StateProposed || held == graphstore.StateSettled ||
		asked == graphstore.StateProposed || asked == graphstore.StateSettled)
}

func maySettle(kind string, proving, author model.Actor) bool {
	if graphstore.IsConversationNode(kind) {
		return graphstore.MaySettleConversationNode(proving)
	}
	return proving.Credential.Holds(model.ScopePerson) || graphstore.SameAuthor(author, proving)
}

const typedSettleRoute = "POST /api/v1/issues/{key}/nodes/{id}/settle"

func allowsTypedSettlement(name, address string) bool {
	if name != typedSettleRoute {
		return false
	}
	ref, ok := text.ParseRef(address, text.Origins{})
	return ok && graphstore.IsConversationNode(ref.Kind)
}

// is 410 ARTIFACT_DELETED, proposed or not (refuseDeletedStandingDocument); the block node of an
type nodeSettleInput struct {
	Actor    *model.Actor `json:"actor"`
	Revision *string      `json:"revision,omitempty"`
}

func (s *server) settleNode(w http.ResponseWriter, r *http.Request) {
	var input nodeSettleInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	notProposed := func(target stateTarget, held string) error {
		return errorf(apicode.NodeNotProposed, "the %s %s is %s, and only a proposed node is settled",
			target.kind, target.address, held)
	}
	s.writeNodeStateAs(w, r, input.Actor, graphstore.StateSettled, nodeStateRule{
		revision: input.Revision,
		refused: func(target stateTarget, stored graphstore.Node, proving model.Actor) error {
			if stored.State != graphstore.StateProposed {
				return notProposed(target, stored.State)
			}
			if !maySettle(target.kind, proving, stored.MadeBy) {
				if graphstore.IsConversationNode(target.kind) {
					return errorf(apicode.SettleNotPermitted, "settling %s requires approve", target.address)
				}
				return errorf(apicode.SettleNotPermitted,
					"this credential may not settle the %s %s: a person settles any proposal, and any other caller only a proposal whose author is the author this credential proves",
					target.kind, target.address)
			}
			return nil
		},
		unheld: func(target stateTarget) error { return notProposed(target, graphstore.StateLive) },
	})
}

type proposedExcerptRead graphExcerptRead

type proposedNode struct {
	Node    model.GraphNode      `json:"node"`
	Excerpt *proposedExcerptRead `json:"excerpt"`
}

type issueProposed struct {
	Issue string         `json:"issue"`
	Nodes []proposedNode `json:"nodes"`
}

var issueProposedQuery = `
	select held.kind, held.id
	from graph_nodes held
	where held.state = '` + graphstore.StateProposed + `'
	  and ` + refs.StandingIssueSQL(`held.kind`, `held.id`) + ` = $1
	  and ` + refs.VisibleRow("held", "$2") + `
	order by held.kind, held.id`

func (s *server) listIssueProposed(w http.ResponseWriter, r *http.Request) {
	reader, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	targets, resolved, err := s.readIssueProposals(withRequestViewer(ctx, reader), reader, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	wantsTrees := wantsDisplayTrees(r)
	footnotes := s.proposedFootnotes(ctx, targets, resolved, wantsTrees)
	read := issueProposed{Issue: key, Nodes: []proposedNode{}}
	shapeBuilt(wantsTrees, func(trees *displayTreeReader) {
		for _, target := range targets {
			if node, found := resolved[target]; found {
				proposed := proposedNode{Node: node.Node}
				if node.Excerpt != nil {
					proposed.Excerpt = &proposedExcerptRead{GraphExcerpt: *node.Excerpt}
					registerGraphText(trees, node.Node, node.Excerpt.BlockID, &proposed.Excerpt.TextTree, node.Excerpt.Text, footnotes[target])
				}
				read.Nodes = append(read.Nodes, proposed)
			}
		}
	})
	WriteJSON(w, http.StatusOK, read)
}

func (s *server) readIssueProposals(ctx context.Context, reader model.Actor, key string) ([]refs.Target, map[refs.Target]refs.ExcerptedNode, error) {
	tx, err := s.beginReferenceRead(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer rollbackReferenceRead(ctx, tx)
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	var seen bool
	err = tx.QueryRow(ctx, sightIssueStatement, key, access.VisibilityArgument(viewer)).Scan(&seen)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !seen {
		return nil, nil, errorf(apicode.NotFound, "issue not found")
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read the issue of the proposed nodes of %s: %w", key, err)
	}
	reader.Viewer = &viewer
	rows, err := tx.Query(ctx, issueProposedQuery, key, refs.VisibilityArg(reader))
	if err != nil {
		return nil, nil, fmt.Errorf("read the proposed nodes of %s: %w", key, err)
	}
	targets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (refs.Target, error) {
		var kind, id string
		if err := row.Scan(&kind, &id); err != nil {
			return refs.Target{}, err
		}
		return refs.Target{Kind: graphstore.AddressKind(kind, id), ID: id}, nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read the proposed nodes of %s: %w", key, err)
	}
	resolved, err := refs.ExcerptedNodes(ctx, tx, reader, targets, s.deps.Origins)
	return targets, resolved, err
}

func (s *server) proposedFootnotes(ctx context.Context, targets []refs.Target, resolved map[refs.Target]refs.ExcerptedNode, trees bool) map[refs.Target]blockTreeSource {
	if !trees {
		return nil
	}
	var keys []refs.Target
	var texts map[refs.Target]drawnText
	for _, target := range targets {
		node, found := resolved[target]
		if !found || node.Excerpt == nil || !strings.Contains(node.Excerpt.Text, "[^") {
			continue
		}
		cutFrom, ofDocument := graphDocumentBlock(node.Node, node.Excerpt.BlockID)
		if !ofDocument {
			continue
		}
		if texts == nil {
			texts = map[refs.Target]drawnText{}
		}
		keys = append(keys, target)
		texts[target] = drawnText{block: cutFrom, text: node.Excerpt.Text}
	}
	if len(keys) == 0 {
		return nil
	}
	var documents footnoteDocuments
	called, _ := calledFootnotes(ctx, s, keys, texts, 0, &documents)
	documents.warnUnread("GET /api/v1/issues/{key}/proposed")
	return called
}
