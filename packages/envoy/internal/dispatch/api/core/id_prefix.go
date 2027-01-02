package core

import (
	"context"
	"errors"

	"log/slog"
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

// WholeID is the id of the one row of kind that prefix starts, "" for none.
func WholeID(ctx context.Context, q Queryer, kind string, scope refs.Scope, prefix string, caller model.Actor, viewer refs.Viewer) (string, error) {
	return wholeIDOf(refs.ResolvePrefix(ctx, q, caller.Recorded(), kind, scope, prefix, viewer))
}

// RequestWholeID is WholeID for a request, whose ambiguous answer also shows the first line of each
// direct post whose session the caller replaced: only the listener knows that.
func (s *Server) RequestWholeID(r *http.Request, kind string, scope refs.Scope, prefix string, caller model.Actor, viewer refs.Viewer) (string, error) {
	who, q := caller.Recorded(), s.Database()
	candidate, err := refs.ResolvePrefix(r.Context(), q, who, kind, scope, prefix, viewer)
	var ambiguous *refs.ErrPrefixAmbiguous
	if errors.As(err, &ambiguous) {
		ctx, confirmed, confirmErr := s.withConfirmedSuccessors(r, viewer, ambiguous.Candidates)
		if confirmErr != nil {
			return "", confirmErr
		}
		if confirmed {
			candidate, err = refs.ResolvePrefix(ctx, q, who, kind, scope, prefix, viewer)
		}
	}
	return wholeIDOf(candidate, err)
}

func wholeIDOf(candidate refs.Candidate, err error) (string, error) {
	switch {
	case err == nil:
		return candidate.ID, nil
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	}
	return "", err
}

func (s *Server) withConfirmedSuccessors(r *http.Request, viewer refs.Viewer, candidates []refs.Candidate) (context.Context, bool, error) {
	ctx := r.Context()
	if viewer.Human || viewer.Session == "" {
		return ctx, false, nil
	}
	asked := map[string]bool{}
	confirmed := false
	for _, candidate := range candidates {
		if candidate.Kind != "comment" || candidate.FirstLine != "" || candidate.DeletedAt != nil {
			continue
		}
		direct, owner, head, _, err := DirectPostOwner(ctx, s.Database(), candidate.ID)
		if err != nil {
			return nil, false, err
		}
		if !direct || asked[owner] {
			continue
		}
		asked[owner] = true
		_, successor, err := s.InDirectConversation(r, owner, head, viewer.Session)
		if err != nil {
			slog.Warn("dispatch: ask the listener whether an id prefix's caller succeeds a direct post's session; the post's first line stays out of the ambiguous answer",
				"post", candidate.ID, "error", err)
			continue
		}
		if successor {
			ctx = refs.WithConfirmedSuccessorOf(ctx, owner)
			confirmed = true
		}
	}
	return ctx, confirmed, nil
}

type WholeIDRead func(kind string, scope refs.Scope, prefix string) (string, error)

// DocumentIDHook is the ID hook of an operation whose path names a document by its id, which the
// caller can write short: it finds the id among those of the documents that the caller may read.
func DocumentIDHook(server func() *Server) func(ctx context.Context, viewer any, path routing.PathValues, hole, prefix string) (string, error) {
	return func(ctx context.Context, viewer any, _ routing.PathValues, _, prefix string) (string, error) {
		caller, human, admitted := AdmittedCallerIn(ctx)
		if !admitted {
			return "", ErrNoAdmittedCaller
		}
		s := server()
		return WholeID(ctx, s.Database(), "artifact", refs.Scope{}, prefix, caller,
			refs.Viewer{Human: human, Origins: s.Deps.Origins, Projects: viewer.(model.Viewer), Documents: true})
	}
}
