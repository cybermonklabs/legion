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

func (testHolds) diagnostics(out *os.File) *os.File { return out }

func (testHolds) eventMarks() []eventline.Option { return nil }

func (testHolds) beforeEventLines() {}

func (testHolds) afterEventLines() {}

func (testHolds) failServeOnSignal(net.Listener) {}

func (testHolds) holdForSignal(context.Context) {}

func (testHolds) stopEnded() {}
