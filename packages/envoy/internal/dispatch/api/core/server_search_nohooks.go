//go:build !testhooks

package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

type searchTestHooks struct{}

func (*searchTestHooks) beforeSearchAskStates(context.Context, bool) error { return nil }

func (*searchTestHooks) afterSearchScan(displaymodel.SearchResponse) {}

func (*searchTestHooks) beforeCrossProjectRead(context.Context) error { return nil }

func (*searchTestHooks) beforeHedgedKeywordRead(ctx context.Context) context.Context { return ctx }

func (*searchTestHooks) keepsLosingKeywordRead() bool { return false }
