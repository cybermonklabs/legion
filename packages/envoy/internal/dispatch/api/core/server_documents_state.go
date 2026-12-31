package core

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

type ServerDocumentsState struct {
	UnguardedReplacements     *metrics.Counter                            `json:"-" dispatch:"private"`
	DocumentRepairs           *metrics.Counter                            `json:"-" dispatch:"private"`
	UnguardedFileReplacements *metrics.Counter                            `json:"-" dispatch:"private"`
	AdviceQueryHook           func(context.Context, pgx.Tx, string) error `json:"-" dispatch:"private"`
}
