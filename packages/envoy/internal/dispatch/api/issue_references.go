package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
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
	var shape readShape
	if latestOnly {
		shape.members = append(shape.members, readShapeMember{"versions", "latest"})
	}
	if includeGraph {
		shape.members = append(shape.members, readShapeMember{"graph", "true"})
	}
	if s.readReferenceDisclosure(w, r, who, latestOnly, shape) {
		return
	}
	noteReadShape(r.Context(), shape)
	trees := wantsDisplayTrees(r)
	var result issueReferencesRead
	var err error
	if includeGraph {
		result, err = s.scopedIssueReferences(r.Context(), who, r.PathValue("key"), latestOnly, trees)
		err = s.issueClosureError(err)
	} else {
		var members []model.ReferenceMember
		var read refs.References
		read, err = s.inClosureRead(r.Context(), who, r.PathValue("key"), false, func(ctx context.Context, tx pgx.Tx, closure refs.References) error {
			var loadErr error
			members, loadErr = s.issueReferenceArtifacts(ctx, tx, closure.Members, latestOnly)
			return loadErr
		})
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
	var result issueReferencesRead
	bound := s.referencesClosureAllowance()
	started := s.clock().Now()
	setup, cancel := s.clock().WithTimeout(ctx, bound+time.Second)
	defer cancel()
	err := s.inReferenceSnapshot(setup, ctx, true, func(ctx context.Context, tx pgx.Tx, viewer model.Viewer) error {
		left := bound - s.clock().Now().Sub(started)
		if left < time.Millisecond {
			return errClosureBudgetSpent
		}
		issue, err := s.loadIssue(ctx, tx, key)
		if errors.Is(err, pgx.ErrNoRows) && !access.SeesEveryRow(viewer) {
			return errorf(apicode.IssueNotFound, "issue not found")
		}
		if err != nil {
			return err
		}
		if !viewerReads(viewer, issue.Project) {
			return errorf(apicode.IssueNotFound, "issue not found")
		}
		q := closureBudget{Tx: tx, clock: s.clock(), started: s.clock().Now(), bound: left}
		readCtx, cancel := s.clock().WithTimeout(ctx, left)
		defer cancel()
		var subjects referenceSubjects
		read, err := s.readReferenceClosure(readCtx, q, who, issue.Key, false, &subjects, viewer)
		if err != nil {
			return err
		}
		who.Viewer = &viewer
		graph, err := s.issueReferenceGraph(readCtx, q, who, issue.Key, read, &subjects)
		if err != nil {
			return err
		}
		if q.remaining() <= 0 {
			return errClosureBudgetSpent
		}
		members, err := s.issueReferenceArtifacts(ctx, tx, read.Members, latestOnly)
		if err != nil {
			return err
		}
		for i := range read.Links {
			read.Links[i].Node = issueLinkNode(read.Links[i].Node)
		}
		for i := range read.LinkedFrom {
			read.LinkedFrom[i].Node = issueLinkNode(read.LinkedFrom[i].Node)
		}
		result = newIssueReferencesRead(model.IssueReferences{
			Members: members, Links: read.Links, LinkedFrom: read.LinkedFrom,
		}, trees)
		result.Graph = graph
		return nil
	})
	return result, err
}

func (s *server) readReferenceClosure(ctx context.Context, q closureBudget, who model.Actor, key string, page bool, subjects *referenceSubjects, viewer model.Viewer) (refs.References, error) {
	load := refs.ClosureWithStatusNames
	if page {
		load = refs.PageClosure
	}
	who.Viewer = &viewer
	read, err := load(ctx, q, who, key, s.deps.Origins, subjects.remember)
	if err != nil {
		return refs.References{}, err
	}
	return seenReferences(ctx, read), nil
}

func (s *server) issueReferenceGraph(ctx context.Context, q closureBudget, who model.Actor, key string, read refs.References, subjects *referenceSubjects) (*issueReferenceGraphRead, error) {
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
	seesProject := referenceSeen(ctx)
	if node.Parent != nil {
		subjects.keys = append(subjects.keys, node.Parent.ID)
	}
	for _, edges := range [][]refs.Edge{incoming, outgoing} {
		for _, edge := range edges {
			if edge.Node.Kind == "issue" {
				subjects.keys = append(subjects.keys, edge.Node.ID)
			} else if seesProject(edge.Node.Project) && isGeneratedStatusReference(&edge.Node) && edge.Excerpt != nil {
				subjects.collect(edge.Source().Head)
			}
		}
	}
	if err := subjects.resolve(ctx, q, read, s.deps.Origins); err != nil {
		return nil, err
	}
	if node.Parent != nil && !subjects.visible[node.Parent.ID] {
		node.Parent = nil
		node.ParentVersion = nil
	}
	project := func(edges []refs.Edge) []graphEdgeRead {
		rows := make([]refs.Edge, 0, len(edges))
		for _, edge := range edges {
			if edge.Node.Kind == "issue" {
				if !subjects.visible[edge.Node.ID] {
					continue
				}
			} else if !seesProject(edge.Node.Project) {
				continue
			}
			if viewerHidesRows(ctx) && isGeneratedStatusReference(&edge.Node) && edge.Excerpt != nil {
				s.projectStatusReferenceExcerpt(&edge, edge.Source().Head, subjects)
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

func (s *server) issueReferenceArtifacts(ctx context.Context, tx pgx.Tx, closure []refs.Member, latestOnly bool) ([]model.ReferenceMember, error) {
	if len(closure) == 0 {
		return []model.ReferenceMember{}, nil
	}
	if err := resumeDocumentReads(ctx, tx); err != nil {
		return nil, err
	}
	refKeys := make([]string, len(closure))
	for index, member := range closure {
		refKeys[index] = member.RefKey
	}
	artifacts, err := s.loadArtifactsByRefKey(ctx, tx, refKeys, latestOnly)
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

func (s *server) issuePageClosure(ctx context.Context, who model.Actor, issueKey string, documents referenceDocumentRead) (refs.References, error) {
	if hidesIssue(ctx, issueKey) {
		return refs.References{}, errorf(apicode.IssueNotFound, "no issue %s", issueKey)
	}
	read, err := s.inClosureRead(ctx, who, issueKey, true, documents)
	if errors.Is(err, pgx.ErrNoRows) {
		return refs.References{}, errorf(apicode.IssueNotFound, "no issue %s", issueKey)
	}
	return read, err
}

func (s *server) issueClosureError(err error) error {
	if err != nil && closureBoundHit(err) {
		return errorf(apicode.ReferencesTimeout,
			"the issue's reference closure ran past its %s bound, so no reference was read; try again later", s.referencesClosureAllowance())
	}
	return err
}
