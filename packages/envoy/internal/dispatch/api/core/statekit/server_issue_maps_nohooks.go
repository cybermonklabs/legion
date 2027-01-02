//go:build !testhooks

package statekit

import (
	"context"
)

type IssueMapsTestHooks struct{}

func (*IssueMapsTestHooks) BeforeDuplicateReadForAPI(context.Context) error { return nil }

func (*IssueMapsTestHooks) BeforeNearCopyGate() {}
