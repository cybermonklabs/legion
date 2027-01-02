//go:build !testhooks

package events

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
)

type relayTestHooks struct{}

func (*relayTestHooks) beforePage() (ended func()) { return func() {} }

func (*relayTestHooks) beforeRead() (ended func()) { return func() {} }

func (*relayTestHooks) runWakes(context.Context, *duty.Work) {}

func (*relayTestHooks) runAfterRead(int64, Gap) {}
