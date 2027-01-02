//go:build !testhooks

package main

import (
	"context"
	"net"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/githubrateevents"
)

type testHolds struct{}

func (*buildOptions) applyTestSettings() {}

func (testHolds) diagnostics(standard *os.File) *os.File { return standard }

func (testHolds) eventMarks() []eventline.Option { return nil }

func (testHolds) beforeLines() {}

func (testHolds) afterLines() {}

func (testHolds) failServeOnSignal(net.Listener) {}

func (testHolds) holdForSignal(context.Context) {}

func (testHolds) stopEnded() {}

func (testHolds) beforeRateRun(context.Context, *githubrateevents.Pass) {}
