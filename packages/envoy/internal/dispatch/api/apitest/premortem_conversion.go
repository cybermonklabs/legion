package apitest

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type PremortemConversion struct {
	Database interface {
		Begin(ctx context.Context) (pgx.Tx, error)
	}
	Reader      model.Actor
	Issue, Slug string
	Entries     []documents.PremortemEntry
	DryRun      bool
}

func (c PremortemConversion) Run(ctx context.Context) (documents.PremortemReport, error) {
	tx, err := c.Database.Begin(ctx)
	if err != nil {
		return documents.PremortemReport{}, fmt.Errorf("begin the conversion: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	report, err := documents.ConvertPremortem(ctx, tx, c.Reader, c.Issue, c.Slug, c.Entries, c.DryRun)
	if err != nil {
		return documents.PremortemReport{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return documents.PremortemReport{}, fmt.Errorf("commit the conversion: %w", err)
	}
	return report, nil
}
