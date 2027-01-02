package issues

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func goneNotPermitted(target stateTarget) error {
	return core.Errorf(apicode.StateNotPermitted,
		"this credential may not move the %s %s to gone: a person alone takes a lens, a finding, a risk or a constraint to gone, with everything that stands under it, and its author marks it overtaken instead",
		target.kind, target.address)
}

func itemBlockRefusal(target stateTarget, asked string) error {
	item, _, _, isItemBlock := refs.ParseItemBlockNode(target.end.Id)
	if !isItemBlock || item.BlockKind() != target.end.Kind {
		return nil
	}
	return core.Errorf(apicode.NodeStateNotWritable,
		"the %s %s is %s and takes no %s: the store keeps no node of a block of an ask, a comment or a message, so every read answers such a block live and no write stores its state",
		target.kind, target.address, graphstore.StateLive, asked)
}

type stateTarget struct {
	kind, address string
	end           graphkit.StoredEnd
}

const askBlockQuery = `
	select artifact_id::text, block_id from document_blocks
	where node_kind = $1 and node_address = $2 and type = any($3)`

func askHoldsState(ctx context.Context, q store.Queryer, reads model.Viewer, who model.Actor, target stateTarget, cache *refs.QuestionBlocksCache) error {
	if graphstore.AddressKind(target.end.Kind, target.end.Id) != refs.BlockNodeKind {
		return nil
	}
	var document, blockID string
	err := q.QueryRow(ctx, askBlockQuery, target.end.Kind, target.end.Id, pmdoc.WaitingTypes()).Scan(&document, &blockID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the ask block %s %s: %w", target.end.Kind, target.end.Id, err)
	}
	questions, err := refs.QuestionMap(ctx, q, who, document, cache)
	if err != nil {
		return fmt.Errorf("read the ask of the block %s %s: %w", target.end.Kind, target.end.Id, err)
	}
	if questions.HasPendingCopies() {
		if questions, err = refs.QuestionMapCopies(ctx, q, reads, who, questions); err != nil {
			return fmt.Errorf("read the copied ask of the block %s %s: %w", target.end.Kind, target.end.Id, err)
		}
	}
	ask, held := questions.Questions[blockID]
	if !held {
		return core.Errorf(apicode.AskHoldsState,
			"the %s %s is an :::ask block, and an ask holds the question's state, not the block: no ask holds this question yet, so nothing was written",
			target.kind, target.address)
	}
	return core.Errorf(apicode.AskHoldsState,
		"the %s %s is an :::ask block: the ask %s holds the question's state. Write the state on the ask. Nothing was written.",
		target.kind, target.address, refs.AskRef(ask))
}

func resultRefusal(target stateTarget, held, asked string) error {
	if target.kind != refs.ResultNodeKind {
		return nil
	}
	return core.Errorf(apicode.NodeStateNotWritable,
		"the %s %s is %s and takes no %s: a recorded result is immutable, and only its retraction route changes its standing",
		target.kind, target.address, held, asked)
}

var goneNodeUnderIssueQuery = `
	select true from graph_nodes held
	where held.kind = $1 and held.id = $2
	  and ` + refs.GoneStandingIssueSQL(`held.kind`, `held.id`, `$5`) + ` = $3
	  and ` + refs.VisibleGoneRow("held", "$4")

func findWrittenNode(ctx context.Context, q store.Queryer, who model.Actor, key, id string) (model.GraphNode, graphkit.StoredEnd, error) {
	node, end, err := findEndUnderIssue(ctx, q, who, key, id)
	var refusal *apicode.Refused
	if err == nil || !errors.As(err, &refusal) || refusal.Code.V1Status() != http.StatusNotFound {
		return node, end, err
	}
	kind, address, ok := graphkit.DecodeNodeAddress(id)
	if !ok {
		return model.GraphNode{}, graphkit.StoredEnd{}, err
	}
	stored := graphkit.StoredEnd{Kind: kind, Id: address}.Stored()
	viewer, viewerErr := refs.ViewerArg(who)
	if viewerErr != nil {
		return model.GraphNode{}, graphkit.StoredEnd{}, viewerErr
	}
	var gone bool
	stop := core.AuthTimeOf(ctx).Span()
	readErr := q.QueryRow(ctx, goneNodeUnderIssueQuery, stored.Kind, stored.Id, key, refs.VisibilityArg(who), viewer).Scan(&gone)
	stop()
	if errors.Is(readErr, pgx.ErrNoRows) {
		return model.GraphNode{}, graphkit.StoredEnd{}, err
	}
	if readErr != nil {
		return model.GraphNode{}, graphkit.StoredEnd{}, fmt.Errorf("read whether %s %s is gone under %s: %w", stored.Kind, stored.Id, key, readErr)
	}
	return model.GraphNode{}, graphkit.StoredEnd{}, graphkit.NodeGone(kind, id)
}

type nodeStateWritten struct {
	Node     graphkit.ReasoningEnd `json:"node"`
	Previous string                `json:"previous" enum:"live,gone,proposed,settled,overtaken"`
}

func (written *nodeStateWritten) nodes() (live, gone []string) {
	if written.Node.State == graphstore.StateGone {
		return nil, []string{written.Node.Address}
	}
	return []string{written.Node.Address}, nil
}

var withholdsStoredNodeState = graphkit.WithholdsStoredGraphNodes((*nodeStateWritten).nodes)

func stateWritten(target stateTarget, node graphstore.Node, previous string) nodeStateWritten {
	return nodeStateWritten{
		Node:     graphkit.ReasoningEnd{Address: target.address, Kind: target.kind, State: node.State, Visibility: node.Visibility},
		Previous: previous,
	}
}

type nodeStateRule struct {
	refused func(target stateTarget, stored graphstore.Node, proving model.Actor) error
	unheld  func(target stateTarget) error
}

type nodeStateChange struct {
	issue, node, asked      string
	proving, reader, writer model.Actor
	rule                    nodeStateRule
}

func findStateTarget(ctx context.Context, q store.Queryer, change nodeStateChange) (target stateTarget, held string, err error) {
	found, end, err := findWrittenNode(ctx, q, change.reader, change.issue, change.node)
	if err != nil {
		return stateTarget{}, "", err
	}
	return stateTarget{kind: found.Kind, address: cmp.Or(found.Ref, change.node), end: end.Stored()}, found.State, nil
}

func (s *Server) changeNodeState(ctx context.Context, tx pgx.Tx, through graphstore.WriteFunc, at time.Time, change nodeStateChange, target stateTarget, held string) (graphstore.Node, string, error) {
	if err := resultRefusal(target, held, change.asked); err != nil {
		return graphstore.Node{}, "", err
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return graphstore.Node{}, "", err
	}
	if err := askHoldsState(ctx, tx, viewer, change.reader, target, s.QuestionBlocksCache); err != nil {
		return graphstore.Node{}, "", err
	}
	conversation := graphstore.IsConversationKind(target.end.Kind)
	node, previous, err := writeNodeState(ctx, tx, through, nodeStateWrite{
		issue: change.issue, target: target, state: change.asked, who: change.writer, at: at,
		allowed: func(stored graphstore.Node) error {
			if conversation {
				if err := conversationStateAllowed(ctx, tx, stored, change.asked, change.proving); err != nil {
					return err
				}
			}
			return change.rule.refused(target, stored, change.proving)
		},
	})
	if errors.Is(err, errNodeNotHeld) {
		err = change.rule.unheld(target)
	}
	if conversation {
		err = conversationnodes.StoreRefusal(err)
	}
	return node, previous, err
}

func (s *Server) writeNodeStateAs(w http.ResponseWriter, r *http.Request, supplied *model.Actor, asked string, rule nodeStateRule) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.writeNodeStateAs(w, r, supplied, asked, rule)
	}) {
		return
	}
	proving, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	var writer model.Actor
	if proving.Credential.Holds(model.ScopePerson) {
		writer, ok = s.ActingPerson(w, r)
	} else {
		writer, ok = s.RequireActor(w, r, supplied)
	}
	if !ok {
		return
	}
	if err := graphstore.CheckAttributeValue(graphstore.AttributeState, asked); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx, key, id := r.Context(), r.PathValue("key"), r.PathValue("id")
	reader, err := s.GraphReader(ctx, proving)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader = reader.Reader()
	tx, err := issuekit.Of(s.Server).BeginReasoningWrite(ctx, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	at, err := issuekit.TransactionNow(ctx, tx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	change := nodeStateChange{issue: key, node: id, asked: asked, proving: proving, reader: reader, writer: writer, rule: rule}
	target, held, err := findStateTarget(ctx, tx, change)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	conversation := graphstore.IsConversationKind(target.end.Kind)
	if conversation {
		change.writer.Credential = proving.Credential
	}
	node, previous, err := s.changeNodeState(ctx, tx, graphstore.Writing(ctx, tx), at, change, target, held)
	var changed []model.Event
	if err == nil && conversation {
		changed, err = s.queueNodeStateChanged(ctx, tx, change.writer, key, target.end.Kind, target.end.Id, previous)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, changed...)
	routing.WriteJSON(w, http.StatusOK, stateWritten(target, node, previous))
}

type nodeStateInput struct {
	Actor *model.Actor `json:"actor"`
	State string       `json:"state" required:"true" enum:"live,gone,proposed,overtaken"`
}

func stateRefusal(target stateTarget, held, asked string) error {
	refused := func(why string) error {
		return core.Errorf(apicode.NodeStateNotWritable, "the %s %s is %s and takes no %s here: %s",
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

func (s *Server) writeNodeStateRoute(w http.ResponseWriter, r *http.Request) {
	var input nodeStateInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.writeNodeStateFrom(w, r, input.Actor, input.State)
}

func (s *Server) writeNodeStateFrom(w http.ResponseWriter, r *http.Request, actor *model.Actor, asked string) {
	s.writeNodeStateAs(w, r, actor, asked, moveRule(asked))
}

func moveRule(asked string) nodeStateRule {
	return nodeStateRule{
		refused: func(target stateTarget, stored graphstore.Node, proving model.Actor) error {
			if err := stateRefusal(target, stored.State, asked); err != nil {
				return err
			}
			if asked == graphstore.StateGone {
				if !graphstore.IsConversationKind(stored.Type.Kind()) && !proving.Credential.Holds(model.ScopePerson) {
					return goneNotPermitted(target)
				}
				return nil
			}
			if takesTheSettleRule(stored.State, asked) && !graphstore.IsConversationKind(stored.Type.Kind()) && !maySettle(proving, stored.MadeBy) {
				return core.Errorf(apicode.StateNotPermitted,
					"this credential may not move the %s %s from %s to %s: a person makes any move into or out of proposed or settled, and any other caller only on a node whose author is the author this credential proves",
					target.kind, target.address, stored.State, asked)
			}
			return nil
		},
		unheld: func(target stateTarget) error {
			if err := stateRefusal(target, graphstore.StateLive, asked); err != nil {
				return err
			}
			if err := itemBlockRefusal(target, asked); err != nil {
				return err
			}
			return core.Errorf(apicode.NodeStateNotWritable,
				"the %s %s is %s and takes no %s yet: the store holds no row of it, which envoy-dispatch backfill-graph-store writes",
				target.kind, target.address, graphstore.StateLive, asked)
		},
	}
}

func takesTheSettleRule(held, asked string) bool {
	return held != asked && (held == graphstore.StateProposed || held == graphstore.StateSettled ||
		asked == graphstore.StateProposed || asked == graphstore.StateSettled)
}

func maySettle(proving, author model.Actor) bool {
	return proving.Credential.Holds(model.ScopePerson) || graphstore.SameAuthor(author, proving)
}

func conversationStateAllowed(ctx context.Context, tx pgx.Tx, stored graphstore.Node, asked string, proving model.Actor) error {
	held, found, err := graphstore.ReadConversationNode(ctx, tx, stored.Type.Kind(), stored.ID)
	if err != nil || !found {
		return err
	}
	err = graphstore.ConversationStateRefusal(stored.Type.Kind(), stored.ID, &held, asked, proving, false)
	var permission *graphstore.ConversationPermissionError
	switch {
	case errors.As(err, &permission) && asked == graphstore.StateSettled:
		return core.Errorf(apicode.SettleNotPermitted, "%s", permission.Error())
	case errors.As(err, &permission):
		return core.Errorf(apicode.StateNotPermitted, "%s", permission.Error())
	case err != nil:
		return core.Errorf(apicode.NodeStateNotWritable, "%s", err.Error())
	}
	return nil
}

func (s *Server) settleNode(w http.ResponseWriter, r *http.Request) {
	var input core.ActorInput
	if !s.DecodeOptionalJSON(w, r, &input) {
		return
	}
	s.settleNodeFrom(w, r, input.Actor)
}

func (s *Server) settleNodeFrom(w http.ResponseWriter, r *http.Request, actor *model.Actor) {
	s.writeNodeStateAs(w, r, actor, graphstore.StateSettled, settleRule())
}

func settleRule() nodeStateRule {
	notProposed := func(target stateTarget, held string) error {
		return core.Errorf(apicode.NodeNotProposed, "the %s %s is %s, and only a proposed node is settled",
			target.kind, target.address, held)
	}
	return nodeStateRule{
		refused: func(target stateTarget, stored graphstore.Node, proving model.Actor) error {
			if stored.State != graphstore.StateProposed {
				return notProposed(target, stored.State)
			}
			if !graphstore.IsConversationKind(stored.Type.Kind()) && !maySettle(proving, stored.MadeBy) {
				return core.Errorf(apicode.SettleNotPermitted,
					"this credential may not settle the %s %s: a person settles any proposal, and any other caller only a proposal whose author is the author this credential proves",
					target.kind, target.address)
			}
			return nil
		},
		unheld: func(target stateTarget) error { return notProposed(target, graphstore.StateLive) },
	}
}

type proposedNode struct {
	Node    model.GraphNode      `json:"node"`
	Excerpt *ProposedExcerptRead `json:"excerpt"`
}

type issueProposed struct {
	Issue string         `json:"issue"`
	Nodes []proposedNode `json:"nodes"`
}

var issueProposedQuery = `
	select held.kind, held.id
	from graph_nodes held
	where held.state = '` + graphstore.StateProposed + `'
	  and ` + refs.StandingIssueSQL(`held.kind`, `held.id`, `$3`) + ` = $1
	  and ` + refs.VisibleRow("held", "$2") + `
	order by held.kind, held.id`

func (s *Server) listIssueProposed(w http.ResponseWriter, r *http.Request) {
	reader, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	targets, resolved, err := s.readIssueProposed(ctx, reader, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if len(targets) == 0 {
		if err := checkkit.Of(s.Server).RequireIssueExists(ctx, key); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	nodes, err := s.proposedNodes(r, "GET /api/v1/issues/{key}/proposed", targets, resolved)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, issueProposed{Issue: key, Nodes: nodes})
}

func (s *Server) readIssueProposed(ctx context.Context, reader model.Actor, key string) ([]refs.Target, map[refs.Target]refs.ExcerptedNode, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, nil, err
	}
	if reader, err = s.GraphReader(ctx, reader); err != nil {
		return nil, nil, err
	}
	viewer, err := refs.ViewerArg(reader)
	if err != nil {
		return nil, nil, err
	}
	rows, err := pool.Query(ctx, issueProposedQuery, key, refs.VisibilityArg(reader), viewer)
	if err != nil {
		return nil, nil, fmt.Errorf("read the proposed nodes of %s: %w", key, err)
	}
	var targets []refs.Target
	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("scan a proposed node of %s: %w", key, err)
		}
		targets = append(targets, refs.Target{Kind: graphstore.AddressKind(kind, id), ID: id})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the proposed nodes of %s: %w", key, err)
	}
	resolved, err := refs.ExcerptedNodes(ctx, pool, reader, targets, s.Deps.Origins)
	if err != nil {
		return nil, nil, err
	}
	targets = slices.DeleteFunc(targets, func(target refs.Target) bool {
		_, found := resolved[target]
		return !found
	})
	return targets, resolved, nil
}

func (s *Server) proposedNodes(r *http.Request, route string, targets []refs.Target, resolved map[refs.Target]refs.ExcerptedNode) ([]proposedNode, error) {
	wantsTrees := texttrees.Wanted(r)
	footnotes, err := s.proposedFootnotes(r.Context(), route, targets, resolved, wantsTrees)
	if err != nil {
		return nil, err
	}
	nodes := make([]proposedNode, len(targets))
	texttrees.ShapeBuilt(wantsTrees, func(trees *texttrees.Reader) {
		for index, target := range targets {
			node := resolved[target]
			nodes[index].Node = node.Node
			if node.Excerpt != nil {
				nodes[index].Excerpt = &ProposedExcerptRead{GraphExcerpt: *node.Excerpt}
				graphkit.RegisterGraphText(trees, node.Node, node.Excerpt.BlockID, &nodes[index].Excerpt.TextTree, node.Excerpt.Text, footnotes[target])
			}
		}
	})
	return nodes, nil
}

func (s *Server) proposedFootnotes(ctx context.Context, route string, targets []refs.Target, resolved map[refs.Target]refs.ExcerptedNode, trees bool) (map[refs.Target]core.BlockTreeSource, error) {
	if !trees {
		return nil, nil
	}
	var keys []refs.Target
	var texts map[refs.Target]graphkit.DrawnText
	for _, target := range targets {
		node := resolved[target]
		if node.Excerpt == nil || !strings.Contains(node.Excerpt.Text, "[^") {
			continue
		}
		cutFrom, ofDocument := refs.GraphDocumentBlock(node.Node, node.Excerpt.BlockID)
		if !ofDocument {
			continue
		}
		if texts == nil {
			texts = map[refs.Target]graphkit.DrawnText{}
		}
		keys = append(keys, target)
		texts[target] = graphkit.DrawnText{Block: cutFrom, Text: node.Excerpt.Text}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	var documents graphkit.FootnoteDocuments
	called, _, err := graphkit.CalledFootnotes(ctx, s.Server, keys, texts, 0, &documents)
	documents.WarnUnread(route)
	return called, err
}

// written (writeNodeState, refuseDeletedStandingDocument), as the pointer route's write out of

type ProposedExcerptRead graphkit.GraphExcerptRead
