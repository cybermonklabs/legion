package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *server) getIssueReferences(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	versionsValues := r.URL.Query()["versions"]
	if len(versionsValues) > 1 {
		s.writeHandlerError(w, r, errorf(apicode.InvalidQuery, "versions must be given once, as all or latest"))
		return
	}
	var latestOnly bool
	if len(versionsValues) == 1 {
		switch versionsValues[0] {
		case "", "all":
		case "latest":
			latestOnly = true
		default:
			s.writeHandlerError(w, r, errorf(apicode.InvalidQuery, "versions must be all or latest"))
			return
		}
	}
	query := r.URL.Query()
	graph := query["graph"]
	if len(graph) > 1 || (len(graph) == 1 && graph[0] != "true" && graph[0] != "false") {
		s.writeHandlerError(w, r, errorf(apicode.InvalidQuery, "graph must be given once, as true or false"))
		return
	}
	includeGraph := len(graph) == 1 && graph[0] == "true"
	if includeGraph && (query.Has("counts") || query.Has("direction")) {
		s.writeHandlerError(w, r, errorf(apicode.InvalidQuery, "graph=true takes neither counts nor direction"))
		return
	}
	if s.readReferenceDisclosure(w, r, who, latestOnly) {
		return
	}
	trees := wantsDisplayTrees(r)
	var result issueReferencesRead
	var err error
	if includeGraph {
		result, err = s.scopedIssueReferences(r.Context(), who, r.PathValue("key"), latestOnly, trees)
		err = s.issueClosureError(err)
	} else {
		var members []model.ReferenceMember
		var read refs.References
		_, members, read, err = s.issueReferenceMembers(r.Context(), who, r.PathValue("key"), latestOnly)
		if err == nil {
			result = newIssueReferencesRead(model.IssueReferences{
				Members: members, Links: read.Links, LinkedFrom: read.LinkedFrom,
			}, trees)
		}
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var answer bytes.Buffer
	if err := json.NewEncoder(&answer).Encode(result); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("encode the issue's references: %w", err))
		return
	}
	if answerNotModified(w, r, s.referencesETag(answer.Bytes(), latestOnly, trees)) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(answer.Bytes())
}

func (s *server) scopedIssueReferences(ctx context.Context, who model.Actor, key string, latestOnly, trees bool) (issueReferencesRead, error) {
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return issueReferencesRead{}, err
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), readRollbackBound)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return issueReferencesRead{}, err
	}
	if _, err := tx.Exec(ctx, refs.ClosureTag+"set local jit = off"); err != nil {
		return issueReferencesRead{}, err
	}
	issue, err := s.loadIssue(ctx, tx, key)
	if err != nil {
		return issueReferencesRead{}, err
	}
	if !viewerReads(viewer, issue.Project) {
		return issueReferencesRead{}, errorf(apicode.NotFound, "issue not found")
	}
	bound := s.referencesClosureAllowance()
	q := closureBudget{Tx: tx, clock: s.clock(), started: s.clock().Now(), bound: bound}
	readCtx, cancel := s.clock().WithTimeout(ctx, bound)
	defer cancel()
	read, err := refs.Closure(readCtx, q, who, issue.Key, s.deps.Origins, projectSeen(ctx))
	if err != nil {
		return issueReferencesRead{}, err
	}
	read, err = seenReferences(readCtx, q, read)
	if err != nil {
		return issueReferencesRead{}, err
	}
	graph, err := s.issueReferenceGraph(readCtx, q, who, issue.Key)
	if err != nil {
		return issueReferencesRead{}, err
	}
	if q.remaining() <= 0 {
		return issueReferencesRead{}, errClosureBudgetSpent
	}
	// Document loads use the transaction's normal statement timeout, outside the link budget.
	if _, err := tx.Exec(ctx, "set local statement_timeout = default"); err != nil {
		return issueReferencesRead{}, err
	}
	members, err := s.issueReferenceArtifacts(ctx, tx, read.Members, latestOnly)
	if err != nil {
		return issueReferencesRead{}, err
	}
	result := newIssueReferencesRead(model.IssueReferences{
		Members: members, Links: read.Links, LinkedFrom: read.LinkedFrom,
	}, trees)
	result.Graph = graph
	for i := range result.Links {
		result.Links[i].Node = issueLinkNode(result.Links[i].Node)
	}
	for i := range result.LinkedFrom {
		result.LinkedFrom[i].Node = issueLinkNode(result.LinkedFrom[i].Node)
	}
	return result, tx.Commit(ctx)
}

func (s *server) issueReferenceGraph(ctx context.Context, q closureBudget, who model.Actor, key string) (*issueReferenceGraphRead, error) {
	node, found, err := refs.Node(ctx, q, who, "issue", key, false)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errorf(apicode.NotFound, "issue not found")
	}
	left := q.remaining()
	if left <= 0 {
		return nil, errClosureBudgetSpent
	}
	incoming, err := refs.Edges(ctx, q, who, refs.Query{
		Kind: "issue", ID: key, Direction: "in", Kinds: []string{"child_of", "blocked_by"},
		Origins: s.deps.Origins, StatementTimeout: left,
	})
	if err != nil {
		return nil, err
	}
	left = q.remaining()
	if left <= 0 {
		return nil, errClosureBudgetSpent
	}
	outgoing, err := refs.Edges(ctx, q, who, refs.Query{
		Kind: "issue", ID: key, Direction: "out", Origins: s.deps.Origins,
		StatementTimeout: left,
	})
	if err != nil {
		return nil, err
	}
	var keys []string
	if node.Parent != nil {
		keys = append(keys, node.Parent.ID)
	}
	for _, edges := range [][]refs.Edge{incoming, outgoing} {
		for _, edge := range edges {
			if edge.Node.Kind == "issue" {
				keys = append(keys, edge.Node.ID)
			}
		}
	}
	visible, err := seenIssueKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(visible))
	for _, key := range visible {
		seen[key] = true
	}
	if node.Parent != nil && !seen[node.Parent.ID] {
		node.Parent = nil
	}
	seesProject := referenceSeen(ctx)
	project := func(edges []refs.Edge) []graphEdgeRead {
		rows := make([]refs.Edge, 0, len(edges))
		for _, edge := range edges {
			if edge.Node.Kind == "issue" {
				if !seen[edge.Node.ID] {
					continue
				}
			} else if !seesProject(edge.Node.Project) {
				continue
			}
			if viewerHidesRows(ctx) && isGeneratedStatusReference(&edge.Node) && edge.Excerpt != nil {
				s.projectStatusReferenceExcerpt(&edge, edge.Source().Head, seesProject)
			}
			edge.Node = issueLinkNode(edge.Node)
			edge.Block = nil
			rows = append(rows, edge)
		}
		return graphEdgeReads(rows, false, nil, nil)
	}
	return &issueReferenceGraphRead{
		Node: model.GraphNode{
			Kind: node.Kind, ID: node.ID, Ref: node.Ref, Parent: node.Parent,
			MadeBy: node.MadeBy, MadeAt: node.MadeAt, ChangedBy: node.ChangedBy, ChangedAt: node.ChangedAt,
		},
		Incoming: project(slices.DeleteFunc(incoming, func(edge refs.Edge) bool { return edge.Node.Kind != "issue" })),
		Outgoing: project(outgoing),
	}, nil
}

func issueLinkNode(node model.GraphNode) model.GraphNode {
	return model.GraphNode{
		Kind: node.Kind, ID: node.ID, Ref: node.Ref, EditedAt: node.EditedAt,
		DeletedAt: node.DeletedAt, DeletedBy: node.DeletedBy,
	}
}

func (s *server) issueReferenceMembers(
	ctx context.Context, who model.Actor, key string, latestOnly bool,
) (model.Issue, []model.ReferenceMember, refs.References, error) {
	issue, err := s.loadIssue(ctx, s.deps.Store.Pool, key)
	if err != nil {
		return model.Issue{}, nil, refs.References{}, err
	}
	closure, err := s.issueClosure(ctx, who, issue.Key)
	if err != nil {
		return model.Issue{}, nil, refs.References{}, err
	}
	members, err := s.issueReferenceArtifacts(ctx, s.deps.Store.Pool, closure.Members, latestOnly)
	return issue, members, closure, err
}

func (s *server) issueReferenceArtifacts(ctx context.Context, q queryer, closure []refs.Member, latestOnly bool) ([]model.ReferenceMember, error) {
	refKeys := make([]string, len(closure))
	for index, member := range closure {
		refKeys[index] = member.RefKey
	}
	artifacts, err := s.loadArtifactsByRefKey(ctx, q, refKeys, latestOnly)
	if err != nil {
		return nil, err
	}
	members := make([]model.ReferenceMember, 0, len(closure))
	for _, closureMember := range closure {
		artifact, ok := artifacts[closureMember.RefKey]
		if !ok {
			return nil, fmt.Errorf("reference target %q disappeared while loading closure", closureMember.RefKey)
		}
		members = append(members, model.ReferenceMember{
			Artifact: *artifact,
			Kind:     closureMember.Kind,
			Address:  closureMember.Address,
			Depth:    closureMember.Depth,
			Via:      closureMember.Via,
		})
	}
	return members, nil
}

func (s *server) issueClosure(ctx context.Context, who model.Actor, issueKey string) (refs.References, error) {
	closure, err := s.inClosureRead(ctx, who, issueKey)
	err = s.issueClosureError(err)
	if err != nil {
		return closure, err
	}
	return seenReferences(ctx, s.deps.Store.Pool, closure)
}

func (s *server) issueClosureError(err error) error {
	if err != nil && closureBoundHit(err) {
		return errorf(apicode.ReferencesTimeout,
			"the issue's reference closure ran past its %s bound, so no reference was read; try again later", s.referencesClosureAllowance())
	}
	return err
}
