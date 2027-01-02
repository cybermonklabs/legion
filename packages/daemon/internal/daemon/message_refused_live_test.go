//go:build e2e

package daemon

type refusedRow struct {
	id    int64
	kind  record.OutboxKind
	topic string
	key   string
}
