package api

// node_state.go serves the node state (spec requirements r-proposed and r-state-closed):
// one write of a node's state (POST /api/v1/issues/{key}/nodes/{id}/state), the settle of a
// proposed node (POST /api/v1/issues/{key}/nodes/{id}/settle), and the proposed nodes of an issue
// (GET /api/v1/issues/{key}/proposed).
//
// The node state takes five values (graphstore.NodeStates) and no other: a word that is none of
// them is graphstore's 400 INVALID_ATTRIBUTE_VALUE, refused before anything is read or stored. The
// state route takes proposed, overtaken and live on any node the store holds that is not gone but
// the block of an `:::ask` block, and gone on a node that belongs to no document alone - a lens, a
// finding, a risk or a constraint - because a document's own write removes its block. gone is
// final: every write on a gone node is 409 NODE_GONE, naming it (nodeGone), the state route's and
// the settle's, and the reasoning routes' write of a lens, a finding, a risk or a pointer on it
// (findWrittenNode). The write that takes a node to gone takes its whole part_of subtree to gone
// with it, at every depth and of every kind, those nodes the caller may not see among them
// (writeNodeState, spec requirement r-proposed), so that move is a person's alone on a lens, a
// finding, a risk and a constraint alike, whatever stands under the node (goneNotPermitted).
// settled goes through the settle alone, which a person makes on any proposal and any other caller
// on a proposal its own credential wrote (maySettle). The state route holds every other move of a
// node into or out of proposed or settled to that one rule too, and refuses any other caller 403
// STATE_NOT_PERMITTED: a move out of settled undoes what a settle decided, a move out of proposed
// ends a proposal and counts a proposed check or plan task as serving its requirement as a settle
// would, and a move into proposed takes a requirement's gaps out of the coverage read and the
// approval request. Both routes share one body (writeNodeStateAs), which records one writer for
// one person, and write through writeNodeState, at graphstore.NoEvent: no event is appended and no
// delivery is sent, as for every node of these kinds (reasoning_write.go), and the reads answer
// the new state at once, since every one of them reads the node's row.
//
// A node that stands on a document an earlier build's delete marked - the document's own node,
// which FindNodeUnderIssue still finds, and a lens, a finding or a risk whose part_of walk ends at
// it, whenever it was written - takes no write of either route: each is 410 ARTIFACT_DELETED,
// naming who deleted the document and when, read under the issue's owner lock before anything is
// written (writeNodeState, refuseDeletedStandingDocument), as the pointer route's write out of
// such a node is. No route of this build marks or restores a document, so the node stays as it
// stood at the delete.
//
// A block of an ask, a comment or a message is a node every read answers, and no node the store
// holds: no writer, the backfill among them, writes a graph_nodes row for one, so every read
// answers it live (refs.StoredStateAndVisibility). The state route refuses it every value, naming
// why (itemBlockRefusal), and the settle refuses it as a node that is not proposed.
//
// A document's `:::ask` block is a node (`<ref_key>#<block id>`, dispatch://<KEY>/spec#b-<block id>
// for the spec's). It marks the question's place in its document and is not a block of the ask's
// own text. Only the ask node (`ask/<uuid>`, dispatch://<KEY>/ask/<uuid>) holds the question's state.
// Both routes refuse a write on the block with 409 ASK_HOLDS_STATE and write nothing
// (askHoldsState). The refusal names the ask that holds the question's state: the block's own
// ask, or the source ask for a copy. If it has neither, the refusal says no ask holds the
// question yet. A write by the ask's own address writes the ask's node as it writes any other.
//
// `{id}` is the node's store address, one percent-encoded path segment that FindNodeUnderIssue
// decodes (node_address.go). A node the caller may not see, a node of another issue and an address
// that names nothing all answer that function's one 404 NOT_FOUND. An interaction stands under no
// issue, so neither route finds one, and a run's state is written by the going path alone.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Codes of the two routes' own refusals, and of a write on a gone node.
const (
	// codeStateNotWritable is a value of the node state the state route does not write on the
	// node it names: settled anywhere, gone on a node of a document, and any value on a node the
	// store holds no row of, a recorded result's among them (resultRefusal), on the settle too.
	codeStateNotWritable = "NODE_STATE_NOT_WRITABLE"
	// codeNodeGone is a write on a node the store holds gone: no write moves such a node, settles
	// it, or writes a lens, a finding, a risk or a pointer on it while it is gone.
	codeNodeGone = "NODE_GONE"
	// codeNotProposed is a settle of a node that is not at proposed.
	codeNotProposed = "NODE_NOT_PROPOSED"
	// codeSettleNotPermitted is a settle by a caller who is neither a person nor the proposal's
	// own author.
	codeSettleNotPermitted = "SETTLE_NOT_PERMITTED"
	// codeStateNotPermitted is a move of a lens, a finding, a risk or a constraint into gone
	// through the state route by a caller who is no person (goneNotPermitted), and any other move
	// of a node into or out of proposed or settled by a caller who is neither a person nor the
	// node's own author (maySettle).
	codeStateNotPermitted = "STATE_NOT_PERMITTED"
	// codeAskHoldsState is a write of any value, the settle's among them, on the block node of an
	// `:::ask` block of a document: the block is only the question's place in its document, and
	// the question's state is its ask node's alone (askHoldsState), so the write is refused.
	codeAskHoldsState = "ASK_HOLDS_STATE"
)

// nodeGone is the 409 NODE_GONE of a write on the node of kind kind that address names, which
// the store holds gone, in words that hold for every node it answers: no write writes on it, and
// for a lens, a finding, a risk or a constraint (refs.StandingKinds), whose gone no write undoes,
// gone is final. A block of a document a version dropped is gone too, and a later version that
// holds the block again restores it, so its refusal says nothing of finality.
func nodeGone(kind, address string) error {
	if slices.Contains(refs.StandingKinds(), kind) {
		return errorf(apicode.NodeGone, "the %s %s is gone, and gone is final: no write writes on it", kind, address)
	}
	return errorf(apicode.NodeGone, "the %s %s is gone: no write writes on it", kind, address)
}

// goneNotPermitted is the 403 STATE_NOT_PERMITTED of a move of target - a lens, a finding, a risk
// or a constraint, the nodes the state route takes to gone (stateRefusal) - into gone by a caller
// who is no person (spec requirement r-proposed). That move takes the node's whole part_of subtree
// to gone with it, those nodes the caller may not see among them, so it is a person's alone: a
// rule that read what stands under the node would tell the caller what stands there. So the
// refusal reads nothing under the node and names the node alone, in the same words whatever stands
// under it, and the node's own author is refused it as every other caller is; an agent marks a
// node it wrote overtaken instead.
func goneNotPermitted(target stateTarget) error {
	return errorf(apicode.StateNotPermitted,
		"this credential may not move the %s %s to gone: a person alone takes a lens, a finding, a risk or a constraint to gone, with everything that stands under it, and its author marks it overtaken instead",
		target.kind, target.address)
}

// itemBlockRefusal is the 409 NODE_STATE_NOT_WRITABLE of a write of asked on target, where target
// is a block of an ask, a comment or a message, which a tuple names by its item's block kind
// (refs.ItemKind.BlockKind, farEndOf) and the store holds no row of, so every read answers it
// live; nil for any other node. With no row there is nothing for the write to move.
func itemBlockRefusal(target stateTarget, asked string) error {
	item, _, _, isItemBlock := refs.ParseItemBlockNode(target.end.id)
	if !isItemBlock || item.BlockKind() != target.end.kind {
		return nil
	}
	return errorf(apicode.NodeStateNotWritable,
		"the %s %s is %s and takes no %s: the store keeps no node of a block of an ask, a comment or a message, so every read answers such a block live and no write stores its state",
		target.kind, target.address, graphstore.StateLive, asked)
}

// stateTarget is the node a write of its state names: its kind as the graph addresses it, the
// address a refusal names it by, and the kind and the id the store keys it by.
type stateTarget struct {
	kind, address string
	end           storedEnd
}

// askBlockQuery answers the document and the block id of the `:::ask` block whose block node the
// store keys by kind $1 and address $2: its row in the document's block index of a type that waits
// on a person ($3, pmdoc.WaitingTypes), which document_blocks_node_address (migration
// 20261111043000) finds. Any other node has no such row.
const askBlockQuery = `
	select artifact_id::text, block_id from document_blocks
	where node_kind = $1 and node_address = $2 and type = any($3)`

// askHoldsState refuses a write on the block node of an `:::ask` block with 409 ASK_HOLDS_STATE
// and returns nil for other nodes. It reads in the write's transaction (q), and only for nodes the
// graph addresses as blocks (graphstore.AddressKind), not lens findings, which are also stored as
// blocks; a block its document's block index holds no ask row of (askBlockQuery) is no `:::ask`
// block. The refusal names the block and the ask that holds the question's state: the ask the
// block's id names in its document's question map for who, the reader the route found the node
// for (refs.QuestionMap), the one rule every read of a question takes. That ask is the block's own
// ask; else, for a copy, the ask its block node's copied_from tuple names; else, for a copy no
// settlement of this build has claimed yet, the ask its opening line names as copied_from. An ask
// who may not see, or a copied ask on a document who may not see, is none of these. The refusal
// names the ask by its own address (refs.AskRef), under the ask's own issue or project document.
// A block the rule gives no ask, one not settled yet, is refused saying no ask holds the question
// yet. In either case the write stores nothing. The map is read as the question-map route reads it
// (references.go): refs.QuestionMap through the server's cache, then, where the map holds a copy
// no ask of its own answers, refs.QuestionMapCopies over the same q.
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

// resultRefusal is the 409 NODE_STATE_NOT_WRITABLE of a write of asked on target, where target is
// a recorded result (refs.ResultNodeKind), which the store holds at held, naming the node's kind,
// its state and the value asked for; nil for any other node. A result is a check_results row,
// which no node route writes: it takes no state, a settle's among them, and only its retraction
// route changes its standing.
func resultRefusal(target stateTarget, held, asked string) error {
	if target.kind != refs.ResultNodeKind {
		return nil
	}
	return errorf(apicode.NodeStateNotWritable,
		"the %s %s is %s and takes no %s: a recorded result is immutable, and only its retraction route changes its standing",
		target.kind, target.address, held, asked)
}

// goneNodeUnderIssueQuery is whether the store holds the node whose stored kind and id are $1 and
// $2 as one every read answers as gone - gone, or a stale node of a standing kind - standing under
// the issue $3 (refs.GoneStandingIssueSQL), for a reader ($4) the node's own kind's predicate
// admits but for that (refs.VisibleGoneRow). A node whose walk ends at a removed document, whose
// row is deleted, stands under the issue the document's address spells: a lens on it and every
// node under it, and the document's own node.
var goneNodeUnderIssueQuery = `
	select true from graph_nodes held
	where held.kind = $1 and held.id = $2
	  and ` + refs.GoneStandingIssueSQL(`held.kind`, `held.id`) + ` = $3
	  and ` + refs.VisibleGoneRow("held", "$4")

// findWrittenNode is the node a write is made on, which id names under the issue key, read for
// who: the node whose state the write moves, or the node a lens is invoked on, a finding is added
// to, a risk is written under or a pointer goes out of. It is FindNodeUnderIssue's node, with the
// end a tuple names it by (findEndUnderIssue). Where that function answers the node does not exist
// and the store holds it gone, or stale (refs.StaleSQL), under the issue for a reader who may see
// it, which every read of the graph leaves out, the write is 409 NODE_GONE, naming the node as id
// names it (nodeGone): gone is final, so no write is made on a gone node, and a stale node and
// everything under it are answered as gone ones. That holds of a lens on a removed document and
// of everything under it too, whichever build removed the document, since the test reads the
// issue a removed document's address spells (goneNodeUnderIssueQuery). Anything else is
// FindNodeUnderIssue's own 404, word for word, so a refusal tells nothing of a node the caller may
// not see, gone or not. A far end of a tuple a write appends - the lens a lens is triggered by, a
// pointer's target - is found through findEndUnderIssue or pointerEnd instead, so a gone one keeps
// that 404.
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

// nodeStateWritten is what one write of a node's state did: the node as the write leaves it - its
// address, its kind, the state it holds now and its visibility - and the state it held before,
// which is its state still where the write found it there and wrote nothing.
type nodeStateWritten struct {
	Node     reasoningEnd `json:"node"`
	Previous string       `json:"previous" enum:"live,gone,proposed,settled,overtaken"`
}

// stateWritten is the answer for a write of target's state that left the store's node as node and
// found it at previous.
func stateWritten(target stateTarget, node graphstore.Node, previous string) nodeStateWritten {
	return nodeStateWritten{
		Node:     reasoningEnd{Address: target.address, Kind: target.kind, State: node.State, Visibility: node.Visibility},
		Previous: previous,
	}
}

// --- the one body of both routes ----------------------------------------------------------------

// nodeStateRule is what tells the two routes of a node's state apart, past the refusals
// writeNodeState makes of every write: refused is the route's rule over the node as the store
// holds it, for the credential proving that proved the caller, nil where the route writes the
// value; and unheld is its refusal of a node the store holds no row of (errNodeNotHeld), which
// every read answers live.
type nodeStateRule struct {
	refused func(target stateTarget, stored graphstore.Node, proving model.Actor) error
	unheld  func(target stateTarget) error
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

// writeNodeStateAs is the one body of POST /api/v1/issues/{key}/nodes/{id}/state and of its
// settle: one write of asked on the node {id} names, by the caller, under rule. The caller is
// resolved once, and its writer by the one rule of both routes: a person - a browser's cookie, or a
// token holding the person scope - as the person it acts for (actingPerson), whichever of her
// credentials made the write, and any other caller as the actor it records (actorFrom), so one
// person's move of a node into proposed and her settle of it name one writer. The value is held to
// the five the node state takes (graphstore.CheckAttributeValue), so a word that is none of them is
// 400 INVALID_ATTRIBUTE_VALUE, naming the attribute and the word, and nothing is read or stored.
// The node is found under the issue for the caller (findWrittenNode): 404 NOT_FOUND for a node the
// caller may not see, and 409 NODE_GONE for a gone one. A recorded result is then 409
// NODE_STATE_NOT_WRITABLE, naming its kind, its state and the value asked for (resultRefusal), and
// the block node of an `:::ask` block is 409 ASK_HOLDS_STATE, naming the ask whose node holds the
// question's state, or saying no ask holds it yet (askHoldsState). The checks run in the same
// transaction and before anything is written, so a refusal stores no tuple and no row. A write by
// the ask's own address goes through writeNodeState as on any other node, and the answer includes
// its state before and after the write. A node that stands on a deleted document, its own node
// among them, is 410 ARTIFACT_DELETED there, under the issue's owner lock and before the route's
// rule, and the refusal stores nothing either. A changed subtree rolls back the whole attempt and
// replans in a fresh transaction, up to statePlanAttempts total attempts, before answering 409
// STATE_CONTENDED.
func (s *server) writeNodeStateAs(w http.ResponseWriter, r *http.Request, supplied *model.Actor, asked string, rule nodeStateRule) {
	proving, resolved, ok := s.resolveCaller(w, r)
	if !ok {
		return
	}
	var writer model.Actor
	if proving.Credential.Holds(model.ScopePerson) {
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
	found, end, err := findWrittenNode(ctx, tx, reader, key, id)
	if err != nil {
		return nodeStateWritten{}, err
	}
	target := stateTarget{kind: found.Kind, address: cmp.Or(found.Ref, id), end: end.stored()}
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
	if err := tx.Commit(ctx); err != nil {
		return nodeStateWritten{}, err
	}
	return stateWritten(target, node, previous), nil
}

// --- POST /api/v1/issues/{key}/nodes/{id}/state -------------------------------------------------

// nodeStateInput is the body of one write of a node's state.
type nodeStateInput struct {
	Actor *model.Actor `json:"actor"`
	// State is the value the node's state is written at: proposed, overtaken or live on any node
	// the store holds that is not gone, but not on the block of an `:::ask` block of a document.
	// Only a person can write gone, on a lens, a finding, a risk or a constraint, taking the node's
	// whole part_of subtree with it. The settle alone writes settled. No other word is a state.
	State string `json:"state" required:"true" enum:"live,gone,proposed,overtaken"`
}

// stateRefusal is the 409 NODE_STATE_NOT_WRITABLE of a write of asked on target, which the store
// holds at held, naming the node's kind, its state and the value asked for; nil where the route
// writes it.
func stateRefusal(target stateTarget, held, asked string) error {
	refused := func(why string) error {
		return errorf(apicode.NodeStateNotWritable, "the %s %s is %s and takes no %s here: %s",
			target.kind, target.address, held, asked, why)
	}
	switch {
	case asked == graphstore.StateSettled:
		return refused("a proposed node is settled by POST /api/v1/issues/{key}/nodes/{id}/settle alone")
	case asked == graphstore.StateGone && !slices.Contains(refs.StandingKinds(), target.kind):
		return refused("a document's own write removes its block and its own routes take out an issue, a document, an ask, " +
			"a comment or a message, so this route writes gone only on a lens, a finding, a risk or a constraint")
	}
	return nil
}

// writeNodeStateRoute is POST /api/v1/issues/{key}/nodes/{id}/state: one write of the state of the
// node {id} names, by the caller (writeNodeStateAs). A node the caller may not see under the issue
// is 404 NOT_FOUND, and a gone node 409 NODE_GONE: gone is final, since proposed, overtaken or live
// would bring back a node its writer took out, and a block of a document a version dropped would
// then read as a present block no version holds. The block node of an `:::ask` block is 409
// ASK_HOLDS_STATE whatever the value, naming the block's own ask or the source ask for a copy,
// or saying no ask holds the question yet (askHoldsState). Nothing is written. A node that stands
// on a deleted document - its own node, or a lens, a finding or a risk on it - is 410
// ARTIFACT_DELETED, naming who deleted it and when, whichever of the five values it asks, and
// nothing is written either (refuseDeletedStandingDocument). The node's kind
// then decides for every other node (stateRefusal): the route writes proposed, overtaken and live
// on any other node the store holds, and gone on a lens, a finding, a risk or a constraint alone,
// and refuses settled and gone on any other node
// with 409 NODE_STATE_NOT_WRITABLE. A node the store holds no row of is the same 409: a block of
// an ask, a comment or a message, of which the store keeps none (itemBlockRefusal), and a node
// written before the store existed that the backfill has not reached yet. A move into gone, which
// the route makes on a lens, a finding, a risk or a constraint alone, is a person's alone
// (goneNotPermitted), read off the credential and nothing under the node, since it takes the
// node's whole part_of subtree with it. Any other move of the node into or out of proposed or
// settled (takesTheSettleRule) then takes the settle's caller rule over the node's made_by
// (maySettle).
// Any other caller is 403 STATE_NOT_PERMITTED, naming the node, and nothing is stored, so the
// shared bearer, which proves no author, makes no such move. The write appends one state tuple,
// written by the caller, and a gone one on each node of the subtree it takes with it too
// (writeNodeState); a write of the state the node holds appends none.
func (s *server) writeNodeStateRoute(w http.ResponseWriter, r *http.Request) {
	var input nodeStateInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeNodeStateAs(w, r, input.Actor, input.State, nodeStateRule{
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
			if takesTheSettleRule(stored.State, input.State) && !maySettle(proving, stored.MadeBy) {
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

// takesTheSettleRule is whether a write of asked on a node the store holds at held is a move the
// settle's caller rule decides (maySettle): a move of the node into or out of proposed or settled,
// other than the settle itself, which this route never writes (stateRefusal). A move into gone,
// out of proposed or settled or not, never reaches this rule: the route holds it to a person alone
// first (goneNotPermitted). A move out of settled undoes what a settle decided; a move out of
// proposed ends a proposal, and counts a proposed check or plan task as serving its requirement as
// a settle would; and a move into proposed takes a requirement's gaps out of the coverage read and
// the approval request. A write of the state the node already holds is none of these: it moves
// nothing and appends no tuple (writeNodeState), so it changes no decision and no count.
func takesTheSettleRule(held, asked string) bool {
	return held != asked && (held == graphstore.StateProposed || held == graphstore.StateSettled ||
		asked == graphstore.StateProposed || asked == graphstore.StateSettled)
}

// --- POST /api/v1/issues/{key}/nodes/{id}/settle ------------------------------------------------

// maySettle is whether the caller whose credential is proving settles a proposal whose made_by is
// author (spec requirement r-proposed): a person settles any proposal - a browser's
// cookie, or a token holding the person scope, the credential actingPerson acts for a person on -
// and any other caller only a proposal whose recorded author is the author its credential proves,
// by the root's one author rule (graphstore.SameAuthor, the Go half of graphstore.AuthorIsSQL,
// which every read binds): the same person for a personal token, the same session for a session
// the broker verified, and the same workload for a pod's service-account token, whose write the
// rule reads as that workload's whether it reserved the node for itself or wrote it project-visible
// under a session its body named. No rule here reads a record any other way. The deployment's
// shared bearer proves no author (graphstore.ProvesAuthor), and every holder of it is one
// credential, so it settles nothing. The state route holds each move takesTheSettleRule names to
// this same rule, so the callers who may settle a node are the callers who may move it into or
// out of proposed or settled.
func maySettle(proving, author model.Actor) bool {
	return proving.Credential.Holds(model.ScopePerson) || graphstore.SameAuthor(author, proving)
}

// settleNode is POST /api/v1/issues/{key}/nodes/{id}/settle: the one write that settles a proposed
// node, appending one state tuple at settled written by the caller (writeNodeStateAs). A node the
// caller may not see under the issue is 404 NOT_FOUND, the same words a node nobody wrote answers;
// a gone node is 409 NODE_GONE; a node that stands on a deleted document, its own node among them,
// is 410 ARTIFACT_DELETED, proposed or not (refuseDeletedStandingDocument); the block node of an
// `:::ask` block is 409 ASK_HOLDS_STATE, naming
// the ask whose node holds the question's state (its own or the source of a copy), or saying no
// ask holds it yet, and writing nothing (askHoldsState); any other node not at proposed, a node
// the store holds no row of among them, which every read answers live, is 409 NODE_NOT_PROPOSED;
// and a caller who is neither a person nor the proposal's own author (maySettle) is 403
// SETTLE_NOT_PERMITTED. A node's author is its made_by: for a block of a document the writer of
// the version that first held the block, not whoever marked it proposed.
func (s *server) settleNode(w http.ResponseWriter, r *http.Request) {
	var input actorInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	notProposed := func(target stateTarget, held string) error {
		return errorf(apicode.NodeNotProposed, "the %s %s is %s, and only a proposed node is settled",
			target.kind, target.address, held)
	}
	s.writeNodeStateAs(w, r, input.Actor, graphstore.StateSettled, nodeStateRule{
		refused: func(target stateTarget, stored graphstore.Node, proving model.Actor) error {
			if stored.State != graphstore.StateProposed {
				return notProposed(target, stored.State)
			}
			if !maySettle(proving, stored.MadeBy) {
				return errorf(apicode.SettleNotPermitted,
					"this credential may not settle the %s %s: a person settles any proposal, and any other caller only a proposal whose author is the author this credential proves",
					target.kind, target.address)
			}
			return nil
		},
		unheld: func(target stateTarget) error { return notProposed(target, graphstore.StateLive) },
	})
}

// --- GET /api/v1/issues/{key}/proposed ----------------------------------------------------------

// proposedExcerptRead is a proposed node's excerpt with the tree of its text: the excerpt an edge
// shows (graphExcerptRead), under a type of its own so the document publishes it as GraphExcerpt,
// the schema the proposed node's excerpt was published under before it carried a tree
// (schemaNames). It is defined over graphExcerptRead, so it declares exactly the fields and tags
// the edge's excerpt declares, and the two schemas cannot drift apart.
type proposedExcerptRead graphExcerptRead

// proposedNode is one proposed node of an issue: the node as every read of the graph answers it -
// its kind, its address, its state and its visibility among the rest - and the excerpt an edge at
// it shows, a block's stored excerpt or the head of the node's own text, null where it has none.
// The excerpt carries its display tree for a caller that sent `Dispatch-Trees: 1`, as an edge's
// does (proposedExcerptRead), and an excerpt cut from a document's block is read with the
// footnotes it calls that its document defines outside the block, as an edge's excerpt of that
// block is (proposedFootnotes).
type proposedNode struct {
	Node    model.GraphNode      `json:"node"`
	Excerpt *proposedExcerptRead `json:"excerpt"`
}

// issueProposed is the nodes under one issue whose state is proposed.
type issueProposed struct {
	Issue string         `json:"issue"`
	Nodes []proposedNode `json:"nodes"`
}

// issueProposedQuery reads the store's nodes at proposed that stand under the issue $1, for a
// reader ($2), in the order of their kind and their id. A node under the issue is one whose
// standing issue is $1 (refs.StandingIssueSQL): the issue itself, a document of the issue and each
// of its blocks, an ask, a comment or a message of the issue and each of their blocks, and the
// lenses, findings, risks and constraints whose part_of walk ends at one of those. The state is
// the literal `proposed`, the predicate of the partial index graph_nodes_proposed
// (20261116172615_graph_nodes_proposed_index.up.sql), so the read takes the few proposed rows the
// store holds through that index rather than every node of the store; the walk runs for those rows
// alone. Each row passes the predicate of its own kind (refs.VisibleRow).
var issueProposedQuery = `
	select held.kind, held.id
	from graph_nodes held
	where held.state = '` + graphstore.StateProposed + `'
	  and ` + refs.StandingIssueSQL(`held.kind`, `held.id`) + ` = $1
	  and ` + refs.VisibleRow("held", "$2") + `
	order by held.kind, held.id`

// listIssueProposed is GET /api/v1/issues/{key}/proposed: each node under the issue whose state is
// proposed and that the caller may see (issueProposedQuery), each answered through the read
// registry's loader of its kind (refs.ExcerptedNodes), which binds that kind's predicate again and
// answers the node whole with its excerpt. It takes no parameter but the issue. An issue nobody
// holds is 404 NOT_FOUND; an issue that holds a proposed node exists, so only an empty list asks
// whether the issue does. For a caller that sent `Dispatch-Trees: 1`, the footnotes of the
// excerpts cut from documents' blocks are read (proposedFootnotes) before each excerpt's tree is
// registered; a caller given no trees reads no document.
func (s *server) listIssueProposed(w http.ResponseWriter, r *http.Request) {
	reader, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := pool.Query(ctx, issueProposedQuery, key, refs.VisibilityArg(reader))
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the proposed nodes of %s: %w", key, err))
		return
	}
	var targets []refs.Target
	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			rows.Close()
			s.writeHandlerError(w, r, fmt.Errorf("scan a proposed node of %s: %w", key, err))
			return
		}
		targets = append(targets, refs.Target{Kind: graphstore.AddressKind(kind, id), ID: id})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the proposed nodes of %s: %w", key, err))
		return
	}
	if len(targets) == 0 {
		if err := s.requireIssueExists(ctx, key); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	// The store keys a document by its ref_key, which is the id its loader reads it by.
	resolved, err := refs.ExcerptedNodes(ctx, pool, reader, targets, s.deps.Origins)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// An excerpt is a cut of the node's text, which no writer stores a tree of, so it is read
	// where it stands (shapeBuilt), in the mode of the node it was cut from (graphTextMode), as an
	// edge's excerpt is (graphEdgeReads): an excerpt cut from a document's block with the footnotes
	// it calls that its document defines outside the block, its source under its node's target,
	// one cut from a document's block or from a block of a comment's or a message's body as a
	// piece, and the head of a node's own text as the whole text it starts (registerGraphText).
	// Each excerpt stands on the heap, so its field stays where it is registered however the list
	// grows after it.
	wantsTrees := wantsDisplayTrees(r)
	footnotes := s.proposedFootnotes(ctx, targets, resolved, wantsTrees)
	read := issueProposed{Issue: key, Nodes: []proposedNode{}}
	shapeBuilt(wantsTrees, func(trees *displayTreeReader) {
		for _, target := range targets {
			// A node its loader answers none of - a block no version holds now - is no node of the
			// graph, and the read leaves it out as every read of the graph does.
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

// proposedFootnotes is, by the target of each proposed node that resolved, the source of the tree
// of its excerpt (blockTreeSource), for a caller given trees (wantsDisplayTrees): the footnotes
// the excerpt calls that its document defines outside the block, where the excerpt is cut from a
// document's block (graphDocumentBlock), read as the reference graph's read reads an edge's
// excerpt of the same block (readGraphFootnotes). The excerpt is a cut of the block's stored text,
// which holds no definition the document writes outside the block, so read alone it reads a call
// of such a label as text, where the document reads a reference. An excerpt of an ask, a comment
// or a message, or of a block of one, is no document's and reads no footnotes. Each node was
// resolved for the caller (refs.ExcerptedNodes), so only a document whose block the caller may
// see is read. Only an excerpt whose text holds a call at all (`[^`) is held, and all of them are
// read in one call of calledFootnotes in the order of targets, so each document is read and
// parsed once however many of its blocks are proposed, and the request reads at most
// footnoteDocumentsMax documents (footnoteDocuments): an excerpt of any further document, as one
// whose document cannot be read or parsed, keeps the tree of its text alone, and a request that
// leaves a document unread logs one line with the count of them (footnoteDocuments.warnUnread).
// A caller given no trees reads no document.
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
