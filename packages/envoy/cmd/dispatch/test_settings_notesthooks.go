//go:build !testhooks

package main

import (
	"context"
	"net"
	"os"

	"github.com/sjawhar/envoy/eventline"
)

type testHolds struct{}

func (*buildOptions) readTestSettings() error { return nil }

func (testHolds) diagnostics() *os.File { return os.Stderr }

func (testHolds) startLines(marks []eventline.Option) { startLines(marks) }

func (testHolds) failServeOnSignal(net.Listener) {}

func (testHolds) holdForSignal(context.Context) {}

func (testHolds) stopEnded() {}
