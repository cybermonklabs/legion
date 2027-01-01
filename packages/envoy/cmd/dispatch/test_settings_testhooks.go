//go:build testhooks

package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/githubrateevents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
)

var (
	eventMarkIntervalBuild       string
	headWriteMaxDeliveriesBuild  string
	headWriteRedeliverAfterBuild string
	holdLinesBuild               string
	stopGraceBuild               string
	serveFailureBuild            string
	holdStopBuild                string
	githubRateFirstAfterBuild    string
)

type testHolds struct {
	limits       delivery.IntakeLimits
	rateFirst    time.Duration
	rateClock    clock.Clock
	marks        []eventline.Option
	lines        bool
	serveFailure bool
	stop         bool
}

func (build *buildOptions) applyTestSettings() {
	if err := build.readTestSettings(); err != nil {
		slog.Error("dispatch: read the build's settings", "error", err)
		os.Exit(1)
	}
}

func (build *buildOptions) readTestSettings() error {
	if eventMarkIntervalBuild != "" {
		every, err := time.ParseDuration(eventMarkIntervalBuild)
		if err != nil || every <= 0 {
			return fmt.Errorf("main.eventMarkIntervalBuild=%q is no duration above zero", eventMarkIntervalBuild)
		}
		build.holds.marks = append(build.holds.marks, eventline.MarkEvery(every))
	}
	if headWriteMaxDeliveriesBuild != "" {
		deliveries, err := strconv.ParseUint(headWriteMaxDeliveriesBuild, 10, 64)
		if err != nil || deliveries == 0 {
			return fmt.Errorf("main.headWriteMaxDeliveriesBuild=%q is no count above zero", headWriteMaxDeliveriesBuild)
		}
		build.holds.limits.HeadWriteMaxDeliveries = deliveries
	}
	if headWriteRedeliverAfterBuild != "" {
		after, err := time.ParseDuration(headWriteRedeliverAfterBuild)
		if err != nil || after <= 0 {
			return fmt.Errorf("main.headWriteRedeliverAfterBuild=%q is no duration above zero", headWriteRedeliverAfterBuild)
		}
		build.holds.limits.HeadWriteRedeliverAfter = after
	}
	var err error
	if build.holds.lines, err = buildSwitch("holdLinesBuild", holdLinesBuild); err != nil {
		return err
	}
	if stopGraceBuild != "" {
		grace, err := time.ParseDuration(stopGraceBuild)
		if err != nil || grace <= 0 || grace >= stopGrace {
			return fmt.Errorf("main.stopGraceBuild=%q is no duration above zero and under stopGrace (%s)", stopGraceBuild, stopGrace)
		}
		build.grace = grace
	}
	if build.holds.serveFailure, err = buildSwitch("serveFailureBuild", serveFailureBuild); err != nil {
		return err
	}
	if build.holds.stop, err = buildSwitch("holdStopBuild", holdStopBuild); err != nil {
		return err
	}
	if githubRateFirstAfterBuild != "" {
		after, err := time.ParseDuration(githubRateFirstAfterBuild)
		if err != nil || after <= 0 {
			return fmt.Errorf("main.githubRateFirstAfterBuild=%q is no duration above zero", githubRateFirstAfterBuild)
		}
		build.holds.rateFirst, build.holds.rateClock = after, clock.Real()
	}
	return nil
}

func buildSwitch(name, value string) (bool, error) {
	if value != "" && value != "on" {
		return false, fmt.Errorf("main.%s=%q is not on", name, value)
	}
	return value == "on", nil
}

func (h testHolds) diagnostics(standard *os.File) *os.File {
	if h.lines {
		return os.Stdout
	}
	return standard
}

func (h testHolds) eventMarks() []eventline.Option { return h.marks }

func (h testHolds) beforeLines() {
	if h.lines {
		holdStandardError()
	}
}

func (h testHolds) afterLines() {
	if h.lines {
		os.Stderr = os.Stdout
	}
}

func (h testHolds) failServeOnSignal(listener net.Listener) {
	if !h.serveFailure {
		return
	}
	received := make(chan os.Signal, 1)
	signal.Notify(received, syscall.SIGUSR2)
	go func() {
		<-received
		_ = listener.Close()
	}()
}

const stopHeldLine = "dispatch: the stop holds its start for a signal"

func (h testHolds) holdForSignal(signals context.Context) {
	if h.stop {
		slog.Info(stopHeldLine)
		<-signals.Done()
	}
}

const stopEndedLine = "dispatch: the ordered stop and its deferred cleanup ended"

func (h testHolds) stopEnded() {
	if h.lines {
		slog.Info(stopEndedLine)
	}
}

func (h testHolds) beforeRateRun(ctx context.Context, pass *githubrateevents.Pass) {
	if h.rateFirst == 0 {
		return
	}
	first := h.rateClock.Now().Add(h.rateFirst)
	timer := h.rateClock.NewTimerAt(first)
	select {
	case <-ctx.Done():
		timer.Stop()
	case <-timer.C():
		pass.Once(ctx, first)
	}
}

const heldStandardErrorFD = 3

func holdStandardError() {
	var stat unix.Stat_t
	if err := unix.Fstat(heldStandardErrorFD, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFIFO {
		slog.Error("dispatch: the held-lines build needs its full standard-error pipe", "fd", heldStandardErrorFD, "error", err)
		os.Exit(2)
	}
	if err := unix.Dup2(heldStandardErrorFD, syscall.Stderr); err != nil {
		slog.Error("dispatch: install the held standard-error pipe", "error", err)
		os.Exit(2)
	}
	if err := unix.SetNonblock(syscall.Stderr, false); err != nil {
		slog.Error("dispatch: make the held standard-error pipe blocking", "error", err)
		os.Exit(2)
	}
	_ = unix.Close(heldStandardErrorFD)
}
