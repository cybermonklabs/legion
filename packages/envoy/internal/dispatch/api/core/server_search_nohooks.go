//go:build !testhooks

package core

import (
	"context"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

type searchTestHooks struct{}

func (*searchTestHooks) BeforeSearchAskStatesForAPI(context.Context, bool) error { return nil }

func (*searchTestHooks) AfterSearchScan(displaymodel.SearchResponse) {}

func (*searchTestHooks) BeforeCrossProjectReadForAPI(context.Context) error { return nil }

func (*searchTestHooks) BeforeHedgedKeywordRead(ctx context.Context) context.Context { return ctx }

func (*searchTestHooks) KeepsLosingKeywordRead() bool { return false }

func (*searchTestHooks) AfterQueryEmbedding() {}
