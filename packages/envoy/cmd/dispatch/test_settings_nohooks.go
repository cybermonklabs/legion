//go:build !testhooks

package main

import (
	"context"
	"net"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
)

type testHolds struct{}

func (*buildOptions) readTestSettings() error { return nil }

func (testHolds) diagnostics(standard *os.File) *os.File { return standard }

func (testHolds) eventMarks() []eventline.Option { return nil }

func (testHolds) beforeLines() {}

func (testHolds) afterLines() {}

func (testHolds) failServeOnSignal(net.Listener) {}

func (testHolds) holdForSignal(context.Context) {}

func (testHolds) stopEnded() {}
