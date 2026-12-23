package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) getIssueReferences(w http.ResponseWriter, r *http.Request) {
	caller, r, ok := s.resolveCaller(w, r)
	if !ok {
		return
	}
	r = requestWithViewer(r, caller)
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
	_, members, read, err := s.issueReferenceMembers(r.Context(), caller, r.PathValue("key"), latestOnly)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees := wantsDisplayTrees(r)
	var answer bytes.Buffer
	if err := json.NewEncoder(&answer).Encode(newIssueReferencesRead(model.IssueReferences{
		Members:    members,
		Truncated:  false,
		Links:      read.Links,
		LinkedFrom: read.LinkedFrom,
	}, trees)); err != nil {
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
	refKeys := make([]string, len(closure.Members))
	for index, member := range closure.Members {
		refKeys[index] = member.RefKey
	}
	artifacts, err := s.loadArtifactsByRefKey(ctx, s.deps.Store.Pool, refKeys, latestOnly)
	if err != nil {
		return model.Issue{}, nil, refs.References{}, err
	}
	// The request's projects, read once for it before the read (issueClosure).
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return model.Issue{}, nil, refs.References{}, err
	}
	members := make([]model.ReferenceMember, 0, len(closure.Members))
	for _, closureMember := range closure.Members {
		artifact, ok := artifacts[closureMember.RefKey]
		if !ok {
			return model.Issue{}, nil, refs.References{}, fmt.Errorf("reference target %q disappeared while loading closure", closureMember.RefKey)
		}
		if unreadProject(viewer, artifact.Project) {
			continue
		}
		members = append(members, model.ReferenceMember{
			Artifact: *artifact,
			Kind:     closureMember.Kind,
			Address:  closureMember.Address,
			Depth:    closureMember.Depth,
			Via:      closureMember.Via,
		})
	}
	return issue, members, closure, nil
}

// refused 503 REFERENCES_TIMEOUT, naming that bound, to be asked again later. It holds the read to
// the projects the request's caller reads now, which ctx carries (requestWithViewer, set where the
// route resolves its caller), read before the read's transaction opens (seenClosure).
func (s *server) issueClosure(ctx context.Context, who model.Actor, issueKey string) (refs.References, error) {
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return refs.References{}, err
	}
	closure, err := s.inClosureRead(ctx, who, viewer, issueKey)
	if err != nil && closureBoundHit(err) {
		return refs.References{}, errorf(apicode.ReferencesTimeout,
			"the issue's reference closure ran past its %s bound, so no reference was read; try again later", s.referencesClosureAllowance())
	}
	return closure, err
}

// referenceFileSource locates the record whose actual document affects the graph node's access.
// A reply's display parent can be a comment or block; the reply's own row supplies its owner.
func referenceFileSource(node model.GraphNode) refs.ReferenceFileSource {
	switch node.Kind {
	case graphstore.KindArtifact:
		return refs.ReferenceFileSource{Kind: "artifact_id", ID: node.ID}
	case "ask", "comment":
		return refs.ReferenceFileSource{Kind: node.Kind, ID: node.ID}
	case "block":
		if parent := node.Parent; parent != nil {
			switch parent.Kind {
			case graphstore.KindArtifact:
				return refs.ReferenceFileSource{Kind: "artifact_id", ID: parent.ID}
			case "ask", "comment":
				return refs.ReferenceFileSource{Kind: parent.Kind, ID: parent.ID}
			}
		}
	}
	return refs.ReferenceFileSource{}
}

func unreadReferenceFile(ctx context.Context, q store.Queryer, viewer model.Viewer, source refs.ReferenceFileSource) (bool, error) {
	if source.Kind == "" || viewerSeesEveryRow(viewer) {
		return false, nil
	}
	hidden, err := refs.HiddenReferenceFiles(ctx, q, viewer, map[refs.ReferenceFileSource]struct{}{source: {}}, "")
	return hidden[source], err
}

func unreadClosureFiles(ctx context.Context, q store.Queryer, viewer model.Viewer, closure refs.References) (map[refs.ReferenceFileSource]bool, error) {
	if viewerSeesEveryRow(viewer) {
		return nil, nil
	}
	var files map[refs.ReferenceFileSource]struct{}
	for _, links := range [...][]model.ReferenceLink{closure.Links, closure.LinkedFrom} {
		for _, link := range links {
			if unreadProject(viewer, link.Node.Project) {
				continue
			}
			if source := referenceFileSource(link.Node); source.Kind != "" {
				if files == nil {
					files = make(map[refs.ReferenceFileSource]struct{})
				}
				files[source] = struct{}{}
			}
		}
	}
	return refs.HiddenReferenceFiles(ctx, q, viewer, files, refs.ClosureTag)
}

// seenClosure holds both lists and the document members to the viewer's projects and the
// conversation files it can read. It does not remove other no-project nodes from a full viewer.
// A member reached through a moved document's address is a lens rather than a document link;
// v1 checks its retired document's project at hydration, and v2 takes members from Links.
func seenClosure(viewer model.Viewer, closure refs.References, hiddenFiles map[refs.ReferenceFileSource]bool) refs.References {
	unread := func(link model.ReferenceLink) bool {
		return unreadProject(viewer, link.Node.Project) || hiddenFiles[referenceFileSource(link.Node)]
	}
	hidden := map[string]bool{}
	for _, link := range closure.Links {
		if link.Node.Kind == graphstore.KindArtifact && unread(link) {
			hidden[link.Node.Ref] = true
		}
	}
	closure.Links = slices.DeleteFunc(closure.Links, unread)
	closure.LinkedFrom = slices.DeleteFunc(closure.LinkedFrom, unread)
	closure.Members = slices.DeleteFunc(closure.Members, func(member refs.Member) bool {
		return member.Kind == graphstore.KindArtifact && hidden[member.Address]
	})
	return closure
}
