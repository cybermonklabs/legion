//go:build testhooks

package core

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

type searchItemsHooks struct {
	// DrainSearchItemsFirst has a search of the present drain search_items_queue before it reads, so
	// that it reads each write committed before it. A test's server has it where no search items
	// worker runs beside it.
	DrainSearchItemsFirst bool
}

func (h searchItemsHooks) BeforeSearchForAPI(ctx context.Context, database *store.Store) error {
	if !h.DrainSearchItemsFirst {
		return nil
	}
	worker, cancel := context.WithCancel(poolguard.WithTransactionTracking(context.Background()))
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	_, err := database.DrainSearchItemsQueue(worker, versions.HeadForm)
	if ended := ctx.Err(); err != nil && ended != nil {
		return fmt.Errorf("%w: %v", ended, err)
	}
	return err
}
