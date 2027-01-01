//go:build !testhooks

package core

import (
	"context"
)

type issueMapsTestHooks struct{}

func (*issueMapsTestHooks) BeforeDuplicateReadForAPI(context.Context) error { return nil }

func (*issueMapsTestHooks) BeforeNearCopyGate() {}
