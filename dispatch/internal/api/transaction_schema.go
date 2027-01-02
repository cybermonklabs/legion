package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/conversations"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	apidelivery "github.com/cybermonklabs/legion/dispatch/internal/api/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/dispatch/internal/rolesend"
)

var _ routing.JSONWriter = (*core.SchemaAnswer)(nil)

type undeliveredWriter struct{ server *server }

func (writer undeliveredWriter) Queue(ctx context.Context, tx pgx.Tx, end rolesend.End) (model.CommitComment, error) {
	return (&conversations.Server{Server: writer.server.Server}).QueueUndelivered(ctx, tx, end)
}

func (undeliveredWriter) UnderSchema(ctx context.Context, write func(context.Context) error) error {
	return apidelivery.UnderBackgroundWriteSchema(ctx, write)
}

func (undeliveredWriter) Fence(ctx context.Context, tx pgx.Tx) pgx.Tx {
	return docs.FenceTransactionSchema(ctx, tx)
}
