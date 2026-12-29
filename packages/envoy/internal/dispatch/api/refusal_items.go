package api

import (
	"context"
	"slices"
	"sync"
)

// refusalItem is a row that a refusal names. Table is the row's table.
type refusalItem struct {
	Table string `json:"table"`
	Kind  string `json:"kind,omitempty"`
	ID    string `json:"id"`
}

type refusalItemsKey struct{}

type refusalItems struct {
	mu    sync.Mutex
	items []refusalItem
}

func (noted *refusalItems) add(item refusalItem) {
	noted.mu.Lock()
	defer noted.mu.Unlock()
	if !slices.Contains(noted.items, item) {
		noted.items = append(noted.items, item)
	}
}

// noteRefusalItem records that the refusal of ctx's request names item, so that a repeat of the request shows the
// refusal only to a reader of the item. It does nothing on a request whose refusal is not kept.
func noteRefusalItem(ctx context.Context, item refusalItem) {
	if noted, keyed := ctx.Value(refusalItemsKey{}).(*refusalItems); keyed {
		noted.add(item)
	}
}
