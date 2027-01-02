//go:build e2e

package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/record"
)

type refusedRow struct {
	id    int64
	kind  record.OutboxKind
	topic string
	key   string
}
