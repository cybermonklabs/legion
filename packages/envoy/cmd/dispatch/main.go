package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// The settings a test build of the server sets with -ldflags -X (cmd/dispatch/BUILD.bazel's
// dispatch_test_event_lines, dispatch_test_held_lines and dispatch_test_failed_serve_lines); each is
// empty in every other build, which keeps production's value.
var (
	// eventMarkIntervalBuild is the interval between the marks of the process's Log
	// (eventline.MarkEvery), a duration.
	eventMarkIntervalBuild string
	// headWriteMaxDeliveriesBuild and headWriteRedeliverAfterBuild lower the delivery intake's
	// head-write cap, a count, and the delay of its hand-backs, a duration
	// (delivery.IntakeLimits).
	headWriteMaxDeliveriesBuild  string
	headWriteRedeliverAfterBuild string
	// holdLinesBuild, set to on, holds the Log's writer from its first mark on and never lets it
	// go (eventline.HoldWriter), as a standard error that takes nothing would, so that a test sees
	// the Log's drain end by the stop's budget while every other log still reaches standard error.
	holdLinesBuild string
	// stopGraceBuild, a duration under stopGrace, stands in for stopGrace as the runtime's grace
	// after a signal (startupState.grace), so that a test sees the Log's drain end by it without
	// waiting out stopGrace.
	stopGraceBuild string
	// serveFailureBuild, set to on, closes the socket the server is served on at SIGUSR2
	// (startupState.listen), which ends Serve with an error as a socket that fails does, so that a
	// test sees the stop a Serve failure begins.
	serveFailureBuild string
	// githubRateFirstAfterBuild, a duration, runs the github_rate pass first that long after it
	// starts, where every other build waits for the next whole minute (githubrateevents.Pass.Run),
	// so that a test sees the pass's first read of ClickHouse's durable without waiting out the
	// minute.
	githubRateFirstAfterBuild string
)

// buildOptions are what the build's settings ask of the process: the options of its Log, whether
// its writer is held (holdLinesBuild), the delivery intake's limits, the runtime's grace after a
// signal, stopGrace unless the build sets stopGraceBuild, whether SIGUSR2 closes the served socket
// (serveFailureBuild), and how long after its start the github_rate pass first runs, zero for the
// next whole minute (githubRateFirstAfterBuild).
type buildOptions struct {
	marks                []eventline.Option
	holdLines            bool
	limits               delivery.IntakeLimits
	grace                time.Duration
	serveFailure         bool
	githubRateFirstAfter time.Duration
}

// buildSettings is what the build's settings ask for, or why a setting does not parse.
func buildSettings() (buildOptions, error) {
	build := buildOptions{grace: stopGrace}
	if eventMarkIntervalBuild != "" {
		every, err := time.ParseDuration(eventMarkIntervalBuild)
		if err != nil || every <= 0 {
			return buildOptions{}, fmt.Errorf("main.eventMarkIntervalBuild=%q is no duration above zero", eventMarkIntervalBuild)
		}
		build.marks = append(build.marks, eventline.MarkEvery(every))
	}
	if headWriteMaxDeliveriesBuild != "" {
		deliveries, err := strconv.ParseUint(headWriteMaxDeliveriesBuild, 10, 64)
		if err != nil || deliveries == 0 {
			return buildOptions{}, fmt.Errorf("main.headWriteMaxDeliveriesBuild=%q is no count above zero", headWriteMaxDeliveriesBuild)
		}
		build.limits.HeadWriteMaxDeliveries = deliveries
	}
	if headWriteRedeliverAfterBuild != "" {
		after, err := time.ParseDuration(headWriteRedeliverAfterBuild)
		if err != nil || after <= 0 {
			return buildOptions{}, fmt.Errorf("main.headWriteRedeliverAfterBuild=%q is no duration above zero", headWriteRedeliverAfterBuild)
		}
		build.limits.HeadWriteRedeliverAfter = after
	}
	if holdLinesBuild != "" {
		if holdLinesBuild != "on" {
			return buildOptions{}, fmt.Errorf("main.holdLinesBuild=%q is not on", holdLinesBuild)
		}
		build.holdLines = true
	}
	if stopGraceBuild != "" {
		grace, err := time.ParseDuration(stopGraceBuild)
		if err != nil || grace <= 0 || grace >= stopGrace {
			return buildOptions{}, fmt.Errorf("main.stopGraceBuild=%q is no duration above zero and under stopGrace (%s)", stopGraceBuild, stopGrace)
		}
		build.grace = grace
	}
	if serveFailureBuild != "" {
		if serveFailureBuild != "on" {
			return buildOptions{}, fmt.Errorf("main.serveFailureBuild=%q is not on", serveFailureBuild)
		}
		build.serveFailure = true
	}
	if githubRateFirstAfterBuild != "" {
		after, err := time.ParseDuration(githubRateFirstAfterBuild)
		if err != nil || after <= 0 {
			return buildOptions{}, fmt.Errorf("main.githubRateFirstAfterBuild=%q is no duration above zero", githubRateFirstAfterBuild)
		}
		build.githubRateFirstAfter = after
	}
	return build, nil
}

// mustBuildSettings is buildSettings, or the process's exit with 1 naming the setting that does not
// parse.
func mustBuildSettings() buildOptions {
	build, err := buildSettings()
	if err != nil {
		slog.Error("dispatch: read the build's settings", "error", err)
		os.Exit(1)
	}
	return build
}

func main() {
	build := mustBuildSettings()
	// The arms stay apart, though the first exits: copylockorder's walk ends no path at os.Exit, so
	// a subcommand's event appends falling through to the server would read as taken before the
	// server's copy lock.
	if len(os.Args) > 1 {
		os.Exit(subcommandMain(os.Args[1:], build.marks))
	} else {
		serveDispatch(build)
	}
}

// serveDispatch serves Dispatch (runDispatch) inside the process's Log, which stops as it returns
// by the server's stop window (startupState.lines); each exit that does not return stops it first
// (exit).
func serveDispatch(build buildOptions) {
	startup := prepareStartup(build)
	startLines(startup.marks)
	if startup.holdLines {
		eventline.HoldWriter(nil, nil)
	}
	defer startup.lines.StopLog()
	runDispatch(startup)
}

// subcommandMain runs the subcommand args names in place of the server, as main finds one in the
// process's arguments. A subcommand that connects to NATS (writesLines) runs inside the process's
// Log, which stops before the process exits with the subcommand's code. The Log starts here and not
// in runSubcommand, since a process starts one Log in its life and the tests run subcommands in
// theirs.
func subcommandMain(args []string, marks []eventline.Option) int {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if sub, ok := subcommandNamed(args[0]); ok && sub.writesLines {
		startLines(marks)
		defer eventline.Stop()
	}
	return runSubcommand(context.Background(), args, processSettings(), os.Stdout, os.Stderr)
}

// startLines starts the process's Log (eventline.Start), named by the host name, the pod's: the
// name the rate reading, the document sockets and the outbox's holds give this process, since its
// registry instance exists only once NATS is connected.
func startLines(marks []eventline.Option) {
	replica, err := os.Hostname()
	if err != nil {
		slog.Warn("dispatch: the event lines name no replica: the host name could not be read", "error", err)
	}
	eventline.Start(eventline.Dispatch, replica, marks...)
}

// exit stops the server's Log by the server's stop window (startupState.lines), writing what it
// still holds queued, and exits with code. Each exit of the server after its Log starts takes it,
// since os.Exit runs no deferred call, main's stop of the Log among them.
func (state *startupState) exit(code int) {
	state.lines.StopLog()
	os.Exit(code)
}

// killAfter is when the runtime kills the process a signal stopped, grace after the signal
// arrived, and zero where stopSignals ended signals, which no kill follows.
func (state *startupState) killAfter(arrived time.Time) time.Time {
	// By identity: stopSignals leaves context.Canceled itself as the cause, and a signal leaves
	// os/signal's error, which errors.Is also reports as context.Canceled.
	if context.Cause(state.signals) == context.Canceled {
		return time.Time{}
	}
	return arrived.Add(state.grace)
}

func runDispatch(startup *startupState) {
	defer startup.stopSignals()
	defer startup.cancel()
	closeStream, closeNATS := startup.connectMessageBus()
	defer closeNATS()
	defer closeStream()
	startup.listenWhileStarting()
	defer startup.stopEarlyHTTP()
	startup.openDatabase()
	startup.prepareServices()
	startup.prepareServiceTokens()
	startup.configureRuntime()
	defer startup.gitHubCalls.ReceiptStream().Close()
	startup.openLeasePool()
	startup.reserveLeases()
	closeWatch, ok := startup.buildAppContext()
	if !ok {
		return
	}
	defer closeWatch()
	if !startup.registerBeforeLoops() {
		return
	}
	startup.startIssuers()
	outboxPool := startup.openOutboxPools()
	startup.configureWakes()
	startup.startStoreLoops()
	closePrivateProjects := startup.startPrivateProjects()
	defer closePrivateProjects()
	startup.startGitHubLoops()
	defer func() {
		startup.cancel()
		startup.stopGitHubRate()
	}()
	waitIntakes := startup.startDelivery()
	if startup.natsClient != nil {
		defer stopIntakesOnExit(startup.cancel, waitIntakes)
	}
	startup.prepareServer()
	startup.startOutbox(outboxPool)
	startup.startLateBackgroundLoops()
	startup.serve()
}
