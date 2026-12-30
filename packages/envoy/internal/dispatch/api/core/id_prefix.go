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
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func writeAmbiguousID(w http.ResponseWriter, r *http.Request, ambiguous *refs.ErrPrefixAmbiguous) {
	candidates := ambiguous.Candidates
	ShapeBuilt(WantsDisplayTrees(r), func(reader *DisplayTreeReader) {
		for index := range candidates {
			if candidate := &candidates[index]; candidate.Kind != "artifact" {
				reader.FirstLineIn(texttrees.ModeOfKind(candidate.Kind), &candidate.FirstLineTree, candidate.FirstLine, candidate.FirstLinePiece)
			}
		}
	})
	code, status := RefusalPair(r, apicode.IDAmbiguous)
	WriteJSON(w, status, ambiguousIDError{
		Candidates: candidates,
		Code:       code,
		Error:      ambiguous.Error(),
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

func (s *Server) WholeID(
	r *http.Request,
	kind string,
	scope refs.Scope,
	prefix string,
	who model.Actor,
	viewer refs.Viewer,
) (string, error) {
	candidate, err := refs.ResolvePrefix(r.Context(), s.Deps.Store.Pool, who, kind, scope, prefix, viewer)
	var ambiguous *refs.ErrPrefixAmbiguous
	if errors.As(err, &ambiguous) {
		ctx, confirmed, confirmErr := s.withConfirmedSuccessors(r, viewer, ambiguous.Candidates)
		if confirmErr != nil {
			return "", confirmErr
		}
		if confirmed {
			candidate, err = refs.ResolvePrefix(ctx, s.Deps.Store.Pool, who, kind, scope, prefix, viewer)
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
		direct, owner, head, _, err := s.DirectPostOwner(ctx, candidate.ID)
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

func (s *Server) WriteIDPrefixError(w http.ResponseWriter, r *http.Request, err error) {
	var ambiguous *refs.ErrPrefixAmbiguous
	if errors.As(err, &ambiguous) {
		writeAmbiguousID(w, r, ambiguous)
		return
	}
	s.WriteHandlerError(w, r, err)
}
