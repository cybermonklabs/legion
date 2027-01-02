package workkit

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/speckit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func SideQuestionWriter(ctx context.Context, q wirekit.Queryer, id string, viewer model.Viewer) (writer string, asked bool, err error) {
	defer sightkit.AuthTimeOf(ctx).Span()()
	whole, ok := access.CanonicalID(id)
	if !ok {
		return "", false, nil
	}
	err = q.QueryRow(ctx, `
		select case when coalesce(agent_question, '') = '' then '' else coalesce(writer, '') end from definitions where id = $1 and `+speckit.DefinitionSourceVisible("definitions", "$2"),
		whole, access.VisibilityArgument(viewer)).Scan(&writer)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return writer, err == nil, err
}
