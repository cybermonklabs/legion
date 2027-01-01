package core

import (
	"context"

	"github.com/jackc/pgx/v5"

	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type DefinitionRecovery struct {
	DefinitionID string `json:"definition_id"`
}

func SideQuestionWriter(ctx context.Context, q Queryer, id string, viewer model.Viewer) (writer string, asked bool, err error) {
	defer AuthTimeOf(ctx).Span()()
	whole, ok := access.CanonicalID(id)
	if !ok {
		return "", false, nil
	}
	err = q.QueryRow(ctx, `
		select case when coalesce(agent_question, '') = '' then '' else coalesce(writer, '') end from definitions where id = $1 and `+DefinitionSourceVisible("definitions", "$2"),
		whole, access.VisibilityArgument(viewer)).Scan(&writer)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return writer, err == nil, err
}
