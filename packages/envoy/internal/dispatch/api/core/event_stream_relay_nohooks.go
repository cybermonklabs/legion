//go:build !testhooks

package core

import "github.com/sjawhar/envoy/internal/dispatch/events"

type relayTestHooks struct{}

func (*relayTestHooks) beforePage() (ended func()) { return func() {} }

func (*relayTestHooks) beforeRead() (ended func()) { return func() {} }

func (*relayTestHooks) runAfterRead(int64, events.Gap) {}
