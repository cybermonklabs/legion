package core

import (
	"context"
	"errors"

	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func writeAmbiguousID(w http.ResponseWriter, r *http.Request, ambiguous *refs.ErrPrefixAmbiguous) {
	candidates := ambiguous.Candidates
	texttrees.ShapeBuilt(texttrees.Wanted(r), func(reader *texttrees.Reader) {
		for index := range candidates {
			if candidate := &candidates[index]; candidate.Kind != "artifact" {
				reader.FirstLineIn(texttrees.ModeOfKind(candidate.Kind), &candidate.FirstLineTree, candidate.FirstLine, candidate.FirstLinePiece)
			}
		}
	})
	WriteBody(w, r, apicode.IDAmbiguous, 0, func(name string) any {
		return ambiguousIDError{Candidates: candidates, Code: name, Error: ambiguous.Error()}
	})
}

func (route ApiRoute) AnswersAmbiguousID() bool {
	if route.IDs != nil && Resolves(*route.IDs) {
		return true
	}
	return slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool {
		return refusal.Code == apicode.IDAmbiguous
	})
}

func namesDirectMessage(candidate refs.Candidate, err error) bool {
	if err == nil {
		return candidate.IssueKey == ""
	}
	var ambiguous *refs.ErrPrefixAmbiguous
	return errors.As(err, &ambiguous) && slices.ContainsFunc(ambiguous.Candidates, func(candidate refs.Candidate) bool {
		return candidate.IssueKey == ""
	})
}

func (s *Server) WholeID(
	ctx context.Context,
	q Queryer,
	kind string,
	scope refs.Scope,
	prefix string,
	caller model.Actor,
	viewer refs.Viewer,
) (string, error) {
	candidate, err := refs.ResolvePrefix(ctx, q, caller.Recorded(), kind, scope, prefix, viewer)
	if kind == "message" && !viewer.Human && viewer.Session != "" && !caller.Credential.Holds(model.ScopePerson) && namesDirectMessage(candidate, err) {
		if err := s.RefuseNamedConversationSession(ctx, q, caller, viewer.Session); err != nil {
			return "", err
		}
	}
	switch {
	case err == nil:
		return candidate.ID, nil
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	}
	return "", err
}

// DocumentIDHook is the ID hook of an operation whose path names a document by its id, which the
// caller can write short: it finds the id among those of the documents that the caller may read.
func DocumentIDHook(server func() *Server) func(ctx context.Context, viewer any, path routing.PathValues, hole, prefix string) (string, error) {
	return func(ctx context.Context, viewer any, _ routing.PathValues, _, prefix string) (string, error) {
		caller, human, admitted := AdmittedCallerIn(ctx)
		if !admitted {
			return "", ErrNoAdmittedCaller
		}
		s := server()
		return s.WholeID(ctx, s.Database(), "artifact", refs.Scope{}, prefix, caller,
			refs.Viewer{Human: human, Origins: s.Deps.Origins, Projects: viewer.(model.Viewer), Documents: true})
	}
}
