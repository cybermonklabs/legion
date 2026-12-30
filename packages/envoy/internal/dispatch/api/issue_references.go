package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *server) getIssueReferences(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	versionsValues := r.URL.Query()["versions"]
	if len(versionsValues) > 1 {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "versions must be given once, as all or latest"))
		return
	}
	var latestOnly bool
	if len(versionsValues) == 1 {
		switch versionsValues[0] {
		case "", "all":
		case "latest":
			latestOnly = true
		default:
			s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "versions must be all or latest"))
			return
		}
	}
	var shape core.ReadShape
	if latestOnly {
		shape.Members = append(shape.Members, core.ReadShapeMember{Name: "versions", Value: "latest"})
	}
	if s.readReferenceDisclosure(w, r, who, latestOnly, shape) {
		return
	}
	core.NoteReadShape(r.Context(), shape)
	members, read, err := s.issueReferenceMembers(r.Context(), who, r.PathValue("key"), latestOnly)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := texttrees.Wanted(r)
	var answer bytes.Buffer
	if err := json.NewEncoder(&answer).Encode(newIssueReferencesRead(model.IssueReferences{
		Members:    members,
		Truncated:  false,
		Links:      read.Links,
		LinkedFrom: read.LinkedFrom,
	}, trees)); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("encode the issue's references: %w", err))
		return
	}
	if core.AnswerNotModified(w, r, core.SightedTag(r.Context(), s.referencesETag(answer.Bytes(), latestOnly, trees))) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(answer.Bytes())
}

// issueReferenceMembers reads the issue's status alone to answer a key no issue has, as
// pgx.ErrNoRows, before it reads the closure. The whole issue row names events, and this route
// reads events only under the closure's budget (issueClosure), so a lock on events answers the bounded refusal.
func (s *server) issueReferenceMembers(
	ctx context.Context, who model.Actor, key string, latestOnly bool,
) ([]model.ReferenceMember, refs.References, error) {
	if _, _, err := core.IssueStatus(ctx, key, core.PooledOwnerRead(s.Deps.Store.Pool)); err != nil {
		return nil, refs.References{}, err
	}
	closure, err := s.issueClosure(ctx, who, key)
	if err != nil {
		return nil, refs.References{}, err
	}
	refKeys := make([]string, len(closure.Members))
	for index, member := range closure.Members {
		refKeys[index] = member.RefKey
	}
	artifacts, err := s.loadArtifactsByRefKey(ctx, s.Deps.Store.Pool, refKeys, latestOnly)
	if err != nil {
		return nil, refs.References{}, err
	}
	if core.ViewerHidesRows(ctx) {
		closure.Links, closure.LinkedFrom = slices.Clone(closure.Links), slices.Clone(closure.LinkedFrom)
		for _, links := range [][]model.ReferenceLink{closure.Links, closure.LinkedFrom} {
			if err := core.ProjectApprovalReferenceLinks(ctx, s.Deps.Store.Pool, links); err != nil {
				return nil, refs.References{}, err
			}
		}
	}
	members := make([]model.ReferenceMember, 0, len(closure.Members))
	for _, closureMember := range closure.Members {
		artifact, ok := artifacts[closureMember.RefKey]
		if !ok {
			return nil, refs.References{}, fmt.Errorf("reference target %q disappeared while loading closure", closureMember.RefKey)
		}
		members = append(members, model.ReferenceMember{
			Artifact: core.VisibleArtifactAttribution(ctx, *artifact),
			Kind:     closureMember.Kind,
			Address:  closureMember.Address,
			Depth:    closureMember.Depth,
			Via:      closureMember.Via,
		})
	}
	return members, closure, nil
}

func (s *server) issueClosure(ctx context.Context, who model.Actor, issueKey string) (refs.References, error) {
	who, err := s.GraphReader(ctx, who)
	if err != nil {
		return refs.References{}, err
	}
	closure, err := s.inClosureRead(ctx, who, issueKey)
	if err != nil && closureBoundHit(err) {
		return refs.References{}, core.Errorf(apicode.ReferencesTimeout,
			"the issue's reference closure ran past its %s bound, so no reference was read; try again later", s.referencesClosureAllowance())
	}
	if err != nil {
		return closure, err
	}
	return seenReferences(ctx, closure), nil
}
