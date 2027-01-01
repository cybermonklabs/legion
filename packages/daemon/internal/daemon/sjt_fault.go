package daemon

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func sjtFault(name string) bool { return os.Getenv("SJT_FAULT") == name }

func sjtScoped(ctx context.Context, pool store.TxPool, what string, scope treelock.Scope, write func(context.Context, pgx.Tx) error) error {
	if sjtFault("no-lock") {
		return store.TransactWith(ctx, pool, pgx.TxOptions{}, write)
	}
	return store.TransactScoped(ctx, pool, what, scope, write)
}

func sjtSaid(text, own string, news bool) string {
	if news && own != "" && sjtFault("told-not-said") {
		return own
	}
	return text
}

// sjtAgain is what the message of a start says now, whatever is written.
func sjtAgain(ctx context.Context, r *outbox, row record.OutboxRow, of record.StartOf, written string) string {
	issue, err := store.ReadOnly(ctx, r.pool, "read an issue", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return r.records.Issue(ctx, tx, row.Issue)
	})
	if err != nil || issue == nil {
		return written
	}
	request := of.Request
	if own, _, more := strings.Cut(written, "\n\n"); !more {
		request.Task = own
	}
	news, err := r.newsForStart(ctx, *issue, request, of.Agent)
	if err != nil || news.task == "" {
		return written
	}
	return news.task
}

var (
	sjtKeysMu sync.Mutex
	sjtKeys   = map[string]int{}
)

func sjtKey(row record.OutboxRow) string {
	key := record.OutboxPublishKey(row.ID, row.CreatedAt)
	if !sjtFault("other-key") || row.FirstPublish == nil {
		return key
	}
	sjtKeysMu.Lock()
	defer sjtKeysMu.Unlock()
	sjtKeys[key]++
	return fmt.Sprintf("%s-%d", key, sjtKeys[key])
}
