//go:build !testhooks

package statekit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type SearchTestHooks struct{}

func (*SearchTestHooks) BeforeSearchAskStatesForAPI(context.Context, bool) error { return nil }

func (*SearchTestHooks) AfterSearchScan(displaymodel.SearchResponse) {}

func (*SearchTestHooks) BeforeCrossProjectReadForAPI(context.Context) error { return nil }

func (*SearchTestHooks) AfterQueryEmbedding() {}
