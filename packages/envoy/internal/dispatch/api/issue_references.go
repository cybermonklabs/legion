package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	members, read, err := s.issueReferenceMembers(r.Context(), who, r.PathValue("key"), latestOnly)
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

// issueReferenceMembers reads the issue's status alone to answer a key no issue has, as
// pgx.ErrNoRows, before it reads the closure. The whole issue row names events (the close
// evidence of its blockers, store.IssueUnmetBlockersOf), and this route reads events only under
// the closure's budget (issueClosure), so a lock on events answers the bounded refusal.
func (s *server) issueReferenceMembers(
	ctx context.Context, who model.Actor, key string, latestOnly bool,
) ([]model.ReferenceMember, refs.References, error) {
	if _, _, err := issueStatus(ctx, key, pooledOwnerRead(s.deps.Store.Pool)); err != nil {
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
	artifacts, err := s.loadArtifactsByRefKey(ctx, s.deps.Store.Pool, refKeys, latestOnly)
	if err != nil {
		return nil, refs.References{}, err
	}
	members := make([]model.ReferenceMember, 0, len(closure.Members))
	for _, closureMember := range closure.Members {
		artifact, ok := artifacts[closureMember.RefKey]
		if !ok {
			return nil, refs.References{}, fmt.Errorf("reference target %q disappeared while loading closure", closureMember.RefKey)
		}
		members = append(members, model.ReferenceMember{
			Artifact: visibleArtifactAttribution(ctx, *artifact),
			Kind:     closureMember.Kind,
			Address:  closureMember.Address,
			Depth:    closureMember.Depth,
			Via:      closureMember.Via,
		})
	}
	return members, closure, nil
}

func (s *server) issueClosure(ctx context.Context, who model.Actor, issueKey string) (refs.References, error) {
	who, err := s.graphReader(ctx, who)
	if err != nil {
		return refs.References{}, err
	}
	var closure refs.References
	err = s.inClosureRead(ctx, func(ctx context.Context, q store.Queryer) error {
		var err error
		closure, err = refs.Closure(ctx, q, who, issueKey, s.deps.Origins)
		return err
	})
	if err != nil {
		return refs.References{}, s.closureReadError(err)
	}
	return seenReferences(ctx, closure), nil
}

func (s *server) issueLinks(ctx context.Context, who model.Actor, issueKey string) (refs.UnnamedReferences, error) {
	who, err := s.graphReader(ctx, who)
	if err != nil {
		return refs.UnnamedReferences{}, err
	}
	var read refs.UnnamedReferences
	err = s.inClosureRead(ctx, func(ctx context.Context, q store.Queryer) error {
		var err error
		read, err = refs.ClosureLinks(ctx, q, who, issueKey, s.deps.Origins)
		return err
	})
	if err != nil {
		return refs.UnnamedReferences{}, s.closureReadError(err)
	}
	seen := seenReferences(ctx, refs.References{Links: read.Links, LinkedFrom: read.LinkedFrom})
	read.Links, read.LinkedFrom = seen.Links, seen.LinkedFrom
	return read, nil
}

func (s *server) issueNewestLinks(ctx context.Context, who model.Actor, key string) (refs.NewestReferences, error) {
	who, err := s.graphReader(ctx, who)
	if err != nil {
		return refs.NewestReferences{}, err
	}
	var read refs.NewestReferences
	err = s.inClosureRead(ctx, func(ctx context.Context, q store.Queryer) error {
		var err error
		read, err = refs.NewestClosureLinks(ctx, q, who, key, s.deps.Origins)
		return err
	})
	if err != nil {
		return refs.NewestReferences{}, s.closureReadError(err)
	}
	seen := seenReferences(ctx, refs.References{Links: read.Links, LinkedFrom: read.LinkedFrom})
	read.Links, read.LinkedFrom = seen.Links, seen.LinkedFrom
	return read, nil
}

func (s *server) closureReadError(err error) error {
	if closureBoundHit(err) {
		return errorf(apicode.ReferencesTimeout,
			"the issue's reference closure ran past its %s bound, so no reference was read; try again later", s.referencesClosureAllowance())
	}
	return err
}
