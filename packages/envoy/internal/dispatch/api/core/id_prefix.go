package core

import (
	"context"
	"errors"

	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// NamedConversationOwnerLogin is the owner used to check a named session in the candidate statement.
func NamedConversationOwnerLogin(caller model.Actor, session string) string {
	if owner := namedConversationOwner(caller, session); owner != nil {
		return model.CanonicalLogin(*owner)
	}
	return ""
}

// OneTripTx lets loaders batch their statements on an existing transaction.
type OneTripTx struct {
	pgx.Tx
	Pool *store.Pool
}

func (t OneTripTx) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return t.Pool.SendTxBatchInOneTrip(ctx, t.Tx, batch)
}

// ReadMessageSnapshot prepares a short-message read on one database snapshot.
func (s *Server) ReadMessageSnapshot(ctx context.Context, prepare func(context.Context, OneTripTx, model.Viewer) error) (context.Context, error) {
	pool := s.Deps.Store.Pool
	snapshot := ctx
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		held, viewer, err := SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		snapshot = held
		return prepare(held, OneTripTx{Tx: tx, Pool: pool}, viewer)
	})
	return snapshot, err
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
	switch {
	case err == nil:
		return candidate.ID, nil
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	}
	return "", err
}
