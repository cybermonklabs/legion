package api

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type bindingHook func(*server, context.Context, pgx.Tx, engineIssue, model.Actor) error

var bindingHooks = []bindingHook{(*server).recomputeIndependentPass}

func (s *server) runBindingHooks(ctx context.Context, tx pgx.Tx, issue engineIssue, actor model.Actor) error {
	for _, run := range bindingHooks {
		if err := run(s, ctx, tx, issue, actor); err != nil {
			return err
		}
	}
	return nil
}
