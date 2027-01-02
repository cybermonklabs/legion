//go:build !testhooks

package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type searchItemsHooks struct{}

func (searchItemsHooks) BeforeSearchForAPI(context.Context, *store.Store) error { return nil }
