//go:build !testhooks

package core

import "context"

type issueMapsTestHooks struct{}

func (*issueMapsTestHooks) beforeDuplicateRead(context.Context) error { return nil }

func (*issueMapsTestHooks) beforeNearCopyGate() {}
