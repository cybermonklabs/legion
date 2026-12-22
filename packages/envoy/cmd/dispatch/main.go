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
// dispatch_test_event_lines); each is empty in every other build, which keeps production's value.
var (
	// eventMarkIntervalBuild is the interval between the marks of the process's Log
	// (eventline.MarkEvery), a duration.
	eventMarkIntervalBuild string
	// headWriteMaxDeliveriesBuild and headWriteRedeliverAfterBuild lower the delivery intake's
	// head-write cap, a count, and the delay of its hand-backs, a duration
	// (delivery.IntakeLimits).
	headWriteMaxDeliveriesBuild  string
	headWriteRedeliverAfterBuild string
)

// buildSettings is what the build's settings ask for: the options of the process's Log and the
// delivery intake's limits, or why a setting does not parse.
func buildSettings() (marks []eventline.Option, limits delivery.IntakeLimits, err error) {
	if eventMarkIntervalBuild != "" {
		every, err := time.ParseDuration(eventMarkIntervalBuild)
		if err != nil || every <= 0 {
			return nil, limits, fmt.Errorf("main.eventMarkIntervalBuild=%q is no duration above zero", eventMarkIntervalBuild)
		}
		marks = append(marks, eventline.MarkEvery(every))
	}
	if headWriteMaxDeliveriesBuild != "" {
		deliveries, err := strconv.ParseUint(headWriteMaxDeliveriesBuild, 10, 64)
		if err != nil || deliveries == 0 {
			return nil, limits, fmt.Errorf("main.headWriteMaxDeliveriesBuild=%q is no count above zero", headWriteMaxDeliveriesBuild)
		}
		limits.HeadWriteMaxDeliveries = deliveries
	}
	if headWriteRedeliverAfterBuild != "" {
		after, err := time.ParseDuration(headWriteRedeliverAfterBuild)
		if err != nil || after <= 0 {
			return nil, limits, fmt.Errorf("main.headWriteRedeliverAfterBuild=%q is no duration above zero", headWriteRedeliverAfterBuild)
		}
		limits.HeadWriteRedeliverAfter = after
	}
	return marks, limits, nil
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
	marks, limits, err := buildSettings()
	if err != nil {
		slog.Error("dispatch: read the build's settings", "error", err)
		os.Exit(1)
	}
	if len(os.Args) > 1 {
		os.Exit(runCommand(os.Args[1:], marks))
	}
	startup := prepareStartup()
	startup.intakeLimits = limits
	startLines(marks)
	defer eventline.Stop()
	runDispatch(startup)
}

// runCommand runs the subcommand args names in place of the server. redeliver-webhooks, the one
// subcommand that connects to NATS, starts the process's Log first, as the server does, so its
// JetStream answers' lines are written, and stops it before the process exits, so none it queued
// is lost; every other subcommand writes no line.
func runCommand(args []string, marks []eventline.Option) int {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if args[0] == "redeliver-webhooks" {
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
	startup.startOutbox()
	startup.configureWakes()
	startup.startStoreLoops()
	closePrivateProjects := startup.startPrivateProjects()
	defer closePrivateProjects()
	startup.startGitHubLoops()
	waitIntakes := startup.startDelivery()
	if startup.natsClient != nil {
		// A stop before serving (the admission wait in serve, below) returns without shutdown, and
		// a panic before serving unwinds past it, so the intakes are stopped here too; after
		// shutdown has waited for them, this returns at once.
		defer stopIntakesOnExit(startup.cancel, waitIntakes)
	}
	startup.prepareServer()
	startup.startLateBackgroundLoops()
	startup.serve()
}
