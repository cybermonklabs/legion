package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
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
	var shape readShape
	if latestOnly {
		shape.members = append(shape.members, readShapeMember{"versions", "latest"})
	}
	if s.readReferenceDisclosure(w, r, who, latestOnly, shape) {
		return
	}
	noteReadShape(r.Context(), shape)
	_, members, read, err := s.issueReferenceMembers(r.Context(), who, r.PathValue("key"), latestOnly)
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
	members := make([]model.ReferenceMember, 0, len(closure.Members))
	for _, closureMember := range closure.Members {
		artifact, ok := artifacts[closureMember.RefKey]
		if !ok {
			return model.Issue{}, nil, refs.References{}, fmt.Errorf("reference target %q disappeared while loading closure", closureMember.RefKey)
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

func (s *server) issueClosure(ctx context.Context, who model.Actor, issueKey string) (refs.References, error) {
	who, err := s.graphReader(ctx, who)
	if err != nil {
		return refs.References{}, err
	}
	closure, err := s.inClosureRead(ctx, who, issueKey)
	if err != nil && closureBoundHit(err) {
		return refs.References{}, errorf(apicode.ReferencesTimeout,
			"the issue's reference closure ran past its %s bound, so no reference was read; try again later", s.referencesClosureAllowance())
	}
	if err != nil {
		return closure, err
	}
	return seenReferences(ctx, closure), nil
}
