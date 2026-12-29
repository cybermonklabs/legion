package core

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/metrics"
)

type ServerDocumentsState struct {
	UnguardedReplacements     *metrics.Counter
	DocumentRepairs           *metrics.Counter
	UnguardedFileReplacements *metrics.Counter
	AdviceQueryHook           func(context.Context, pgx.Tx, string) error
}
