package api

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type storedReachSource struct {
	credential       []byte
	revision         string
	interestRevision uint64
}

func saveReachSource(ctx context.Context, tx pgx.Tx, kind, sourceID string, source storedReachSource) error {
	_, err := tx.Exec(ctx, `insert into reach_sources (kind, source_id, credential, recipient_revision, recipient_interest_revision)
		values ($1, $2, $3::jsonb, nullif($4, ''), nullif($5, '0'))`, kind, sourceID,
		source.credential, source.revision, strconv.FormatUint(source.interestRevision, 10))
	if err != nil {
		return fmt.Errorf("save the original delivery credential: %w", err)
	}
	return nil
}

func readReachSource(ctx context.Context, q queryer, kind, sourceID string) (storedReachSource, error) {
	var source storedReachSource
	var interestRevision string
	err := q.QueryRow(ctx, `select credential, coalesce(recipient_revision, ''), coalesce(recipient_interest_revision, '0')
		from reach_sources where kind = $1 and source_id = $2`, kind, sourceID).
		Scan(&source.credential, &source.revision, &interestRevision)
	if err != nil {
		return storedReachSource{}, err
	}
	source.interestRevision, err = strconv.ParseUint(interestRevision, 10, 64)
	return source, err
}

func (source storedReachSource) viewer(ctx context.Context, q queryer) (model.Viewer, error) {
	var viewer model.Viewer
	if err := q.QueryRow(ctx, `select
		coalesce(v->>'person', ''), coalesce(v->>'session', ''), (v->>'open')::boolean,
		(v->>'private')::boolean, v->'sees', v->'lists'
		from (select `+access.ResolveArgumentSQL("$1")+` as v) as resolved`, source.credential).
		Scan(&viewer.Person, &viewer.Session, &viewer.Open, &viewer.AnyPrivate, &viewer.Sees, &viewer.Lists); err != nil {
		return model.Viewer{}, fmt.Errorf("resolve the original delivery credential: %w", err)
	}
	viewer.Restricted = !viewer.Open
	return viewer, nil
}
