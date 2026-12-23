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
)

// buildOptions are what the build's settings ask of the process: the options of its Log, whether
// its writer is held (holdLinesBuild), the delivery intake's limits, the runtime's grace after a
// signal, stopGrace unless the build sets stopGraceBuild, and whether SIGUSR2 closes the served
// socket (serveFailureBuild).
type buildOptions struct {
	marks        []eventline.Option
	holdLines    bool
	limits       delivery.IntakeLimits
	grace        time.Duration
	serveFailure bool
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

// Background work is classified at each start in this command. Woken loops run on a wake,
// retry or due time and may also run at startup. Boot passes and fills start at boot and may
// retry unfinished work without becoming recurring passes. Timers that stay check for work on a recurring
// schedule even without a notification. Held duties keep a renewable hold across passes or
// deliveries. Per-process workers serve one process's own connections or memory. The one-shot
// boot repairs (boot_repairs.go) are boot passes with retries: each runs under a lease of its own
// once the registry of live servers admits the process (a step-on process: once its readiness
// gate opens), until a pass of it reports that it needs no more attempts on this process.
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
// (stopLines); each exit that does not return stops it first (exit).
func serveDispatch(build buildOptions) {
	startup := prepareStartup(build)
	startLines(startup.marks)
	if startup.holdLines {
		eventline.HoldWriter(nil, nil)
	}
	defer startup.stopLines()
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

// stopLines stops the server's Log by the server's stop window (startupState.lines), writing what
// it still holds queued.
func (state *startupState) stopLines() {
	state.lines.StopLog()
}

// exit stops the server's Log (stopLines) and exits with code. Each exit of the server after its
// Log starts takes it, since os.Exit runs no deferred call, main's stop of the Log among them.
func (state *startupState) exit(code int) {
	state.stopLines()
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

// stopBegan opens the server's stop window as the process context ends with no signal: a Serve
// failure, a refusal by the registry of live server processes or an exit of the boot, each of which
// cancels it. A signal leaves its own error as the context's cause, and puts its kill into the
// window itself (killAfter).
func (state *startupState) stopBegan() {
	if context.Cause(state.ctx) == context.Canceled {
		state.lines.Begin()
	}
}

// runDispatch serves Dispatch from startup, the state prepareStartup resolved, until it stops:
// main's whole run, and the cmd/dispatch test binary's signed-IAP fixture role
// (iap_fixture_entry_test.go), which hands it a startup whose boot reads IAP's keys from a
// loopback key set, the one bootConfig.IAPKeySetURL injection no setting makes.
func runDispatch(startup *startupState) {
	defer startup.stopSignals()
	defer startup.cancel()
	// Defer the watch end and both NATS closes here so a boot return also cleans up what it
	// opened. End the watch while its publisher can still delete the consumer, then close the
	// agent-stream connection, then the publisher.
	closeStream, closeNATS := startup.connectMessageBus()
	defer closeNATS()
	defer closeStream()
	// After the publisher's bounded stream check, a step-on process (DISPATCH_MIGRATE_STEP=on)
	// listens and answers its probes while it waits for release prerequisites. A stop before
	// its gate opens drains that server.
	startup.listenWhileStarting()
	defer startup.stopEarlyHTTP()
	startup.openDatabase()
	startup.prepareServices()
	startup.prepareServiceTokens()
	startup.configureRuntime()
	// Deferred before the later cleanup defers so the close runs after them, on every return
	// including a boot return before the server starts. Dispatch's GitHub loops are not waited
	// for, so an attempt one of its installation-token clients makes after the close is refused
	// by the counter rather than sent without a receipt.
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
	// Stop the rate publisher once serving has stopped, after the HTTP drain and the intakes' stop
	// (deferred below, so run before this), and join it before closing its NATS connection. Its
	// final flush ends by the serving exit deadline (githubrateevents.Config.StopBy), and within
	// githubrateevents.ShutdownGrace on a stop before serving began.
	defer func() {
		startup.cancel()
		startup.stopGitHubRate()
	}()
	waitIntakes := startup.startDelivery()
	if startup.natsClient != nil {
		// A stop before serving (the admission wait in serve, below) returns without shutdown, and
		// a panic before serving unwinds past it, so the intakes are stopped here too; after
		// shutdown has waited for them, this returns at once.
		defer stopIntakesOnExit(startup.cancel, waitIntakes)
	}
	startup.prepareServer()
	startup.startOutbox(outboxPool)
	startup.startLateBackgroundLoops()
	startup.serve()
}
