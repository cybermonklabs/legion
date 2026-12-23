package main

import (
	"cmp"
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
// dispatch_test_event_lines and dispatch_test_held_lines); each is empty in every other build,
// which keeps production's value.
var (
	// eventMarkIntervalBuild is the interval between the marks of the process's Log
	// (eventline.MarkEvery), a duration.
	eventMarkIntervalBuild string
	// headWriteMaxDeliveriesBuild and headWriteRedeliverAfterBuild lower the delivery intake's
	// head-write cap, a count, and the delay of its hand-backs, a duration
	// (delivery.IntakeLimits).
	headWriteMaxDeliveriesBuild  string
	headWriteRedeliverAfterBuild string
	// serverLogsBuild, set to stdout, sends every log the server writes besides the Log's lines to
	// standard output (serverLogs), so that a test that holds standard error holds the Log alone.
	serverLogsBuild string
	// stopGraceBuild, a duration under stopGrace, is the budget the Log's drain keeps within after
	// a signal (stopLines), so that a test sees the drain give up by it without waiting out
	// stopGrace.
	stopGraceBuild string
)

// buildSettings is what the build's settings ask for: the options of the process's Log, the
// delivery intake's limits and the budget of the Log's drain after a signal, zero for stopGrace,
// or why a setting does not parse.
func buildSettings() (marks []eventline.Option, limits delivery.IntakeLimits, linesGrace time.Duration, err error) {
	if eventMarkIntervalBuild != "" {
		every, err := time.ParseDuration(eventMarkIntervalBuild)
		if err != nil || every <= 0 {
			return nil, limits, 0, fmt.Errorf("main.eventMarkIntervalBuild=%q is no duration above zero", eventMarkIntervalBuild)
		}
		marks = append(marks, eventline.MarkEvery(every))
	}
	if headWriteMaxDeliveriesBuild != "" {
		deliveries, err := strconv.ParseUint(headWriteMaxDeliveriesBuild, 10, 64)
		if err != nil || deliveries == 0 {
			return nil, limits, 0, fmt.Errorf("main.headWriteMaxDeliveriesBuild=%q is no count above zero", headWriteMaxDeliveriesBuild)
		}
		limits.HeadWriteMaxDeliveries = deliveries
	}
	if headWriteRedeliverAfterBuild != "" {
		after, err := time.ParseDuration(headWriteRedeliverAfterBuild)
		if err != nil || after <= 0 {
			return nil, limits, 0, fmt.Errorf("main.headWriteRedeliverAfterBuild=%q is no duration above zero", headWriteRedeliverAfterBuild)
		}
		limits.HeadWriteRedeliverAfter = after
	}
	if serverLogsBuild != "" && serverLogsBuild != "stdout" {
		return nil, limits, 0, fmt.Errorf("main.serverLogsBuild=%q is not stdout", serverLogsBuild)
	}
	if stopGraceBuild != "" {
		grace, err := time.ParseDuration(stopGraceBuild)
		if err != nil || grace <= exitAfterLines || grace >= stopGrace {
			return nil, limits, 0, fmt.Errorf("main.stopGraceBuild=%q is no duration above exitAfterLines (%s) and under stopGrace (%s)", stopGraceBuild, exitAfterLines, stopGrace)
		}
		linesGrace = grace
	}
	return marks, limits, linesGrace, nil
}

// serverLogs is where the server writes every log but the Log's lines: standard error, or
// standard output in a build that sets serverLogsBuild.
func serverLogs() *os.File {
	if serverLogsBuild == "stdout" {
		return os.Stdout
	}
	return os.Stderr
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
	startup := prepareStartup()
	startLines(startup.marks)
	defer startup.stopLines()
	runDispatch(startup)
}

// subcommandMain runs the subcommand args names in place of the server, as prepareStartup finds
// one in the process's arguments. A subcommand that connects to NATS (writesLines) runs inside the
// process's Log, which stops before the process exits with the subcommand's code. The Log starts
// here and not in runSubcommand, since a process starts one Log in its life and the tests run
// subcommands in theirs.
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

// stopLines stops the server's Log, writing what it still holds queued (eventline.StopBy). On a
// stop that a signal began it gives up exitAfterLines before stopGrace (a test build's
// linesGrace) has passed since the signal, so the exit still comes before the runtime's kill; on
// any other exit it waits as long as eventline.Stop does.
func (state *startupState) stopLines() {
	if signalled := state.signalledAt(); !signalled.IsZero() {
		eventline.StopBy(signalled.Add(cmp.Or(state.linesGrace, stopGrace) - exitAfterLines))
		return
	}
	eventline.Stop()
}

// exit stops the server's Log (stopLines) and exits with code. Each exit of the server after its
// Log starts takes it, since os.Exit runs no deferred call, main's stop of the Log among them.
func (state *startupState) exit(code int) {
	state.stopLines()
	os.Exit(code)
}

// signalledAt is when a signal stopped the process, which starts the stop's budget (stopGrace),
// and zero where none did. The first call after the signal takes the time, and prepareStartup
// makes one as the signal ends signals (context.AfterFunc), so every later call reads that time
// and not its own.
func (state *startupState) signalledAt() time.Time {
	// By identity: stopSignals leaves context.Canceled itself as the cause, and a signal leaves
	// os/signal's error, which errors.Is also reports as context.Canceled.
	if cause := context.Cause(state.signals); cause == nil || cause == context.Canceled {
		return time.Time{}
	}
	now := time.Now()
	state.signalled.CompareAndSwap(nil, &now)
	return *state.signalled.Load()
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
