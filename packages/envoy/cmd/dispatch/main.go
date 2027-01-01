package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

type buildOptions struct {
	limits               delivery.IntakeLimits
	grace                time.Duration
	githubRateFirstAfter time.Duration
	holds                testHolds
}

func mustBuildSettings() buildOptions {
	build := buildOptions{grace: stopGrace}
	if err := build.readTestSettings(); err != nil {
		slog.Error("dispatch: read the build's settings", "error", err)
		os.Exit(1)
	}
	return build
}

const fullMarginBootClockEnv = "DISPATCH_FULL_MARGIN_BOOT_CLOCK"
const fullMarginBootClockMessage = "dispatch: full-margin boot clock"

func fullMarginBootTime(phase string) {
	if os.Getenv(fullMarginBootClockEnv) == "1" {
		fmt.Fprintf(os.Stderr, "%s phase=%q at=%s\n", fullMarginBootClockMessage, phase, time.Now().UTC().Format(time.RFC3339Nano))
	}
}

func main() {
	setDefaultLogger(os.Stderr)
	fullMarginBootTime("main")
	build := mustBuildSettings()
	logOutsideTurns()
	if len(os.Args) > 1 {
		os.Exit(subcommandMain(os.Args[1:], build.holds.eventMarks()))
	} else {
		serveDispatch(build)
	}
}

func serveDispatch(build buildOptions) {
	startup := prepareStartup(build)
	startup.holds.beforeLines()
	startLines(startup.holds.eventMarks())
	startup.holds.afterLines()
	defer startup.lines.StopLog()
	runDispatch(startup)
}

func subcommandMain(args []string, marks []eventline.Option) int {
	if sub, ok := subcommandNamed(args[0]); ok && sub.writesLines {
		startLines(marks)
		defer eventline.Stop()
	}
	return runSubcommand(context.Background(), args, processSettings(), os.Stdout, os.Stderr)
}

func startLines(marks []eventline.Option) {
	replica, err := os.Hostname()
	if err != nil {
		slog.Warn("dispatch: the event lines name no replica: the host name could not be read", "error", err)
	}
	eventline.Start(eventline.Dispatch, replica, marks...)
}

func (state *startupState) exit(code int) {
	state.lines.Begin()
	if receipts := state.gitHubCalls.ReceiptStream(); receipts != nil {
		receipts.Close()
	}
	state.stopping.wait("log lines", state.closeLogLines)
	state.lines.StopLog()
	os.Exit(code)
}

func (state *startupState) killAfter(arrived time.Time) time.Time {
	if context.Cause(state.signals) == context.Canceled {
		return time.Time{}
	}
	return arrived.Add(state.grace)
}

func runDispatch(startup *startupState) {
	defer startup.stopping.end()
	defer startup.stopping.wait("log lines", startup.startLogLines())
	defer startup.holds.stopEnded()
	defer startup.stopSignals()
	defer startup.cancel()
	defer startup.stopping.wait("access lines", startup.startAccessLines())
	closeNATS := startup.connectMessageBus()
	defer startup.stopping.wait("NATS connections", closeNATS)
	startup.listenWhileStarting()
	defer startup.stopEarlyHTTP()
	fullMarginBootTime("database begin")
	startup.openDatabase()
	fullMarginBootTime("database end")
	startup.prepareServices()
	startup.prepareServiceTokens()
	startup.configureRuntime()
	defer startup.gitHubCalls.ReceiptStream().Close()
	if !startup.buildAppContext() {
		return
	}
	if !startup.registerBeforeLoops() {
		return
	}
	startup.startIssuers()
	outboxPool := startup.openOutboxPools()
	startup.configureWakes()
	startup.startStoreLoops()
	closePrivateProjects := startup.startPrivateProjects()
	defer startup.stopping.wait("NATS connections of the rooms and the private projects", func() {
		closeTogether(closePrivateProjects, startup.closeRooms)
	})
	stopGitHubLoops := startup.startGitHubLoops()
	defer func() {
		startup.cancel()
		startup.stopping.wait(jobs[jobCIReconcile].name+", "+jobs[jobCIVerify].name, stopGitHubLoops)
		startup.stopping.wait(jobs[jobGitHubRatePublisher].name, startup.stopGitHubRate)
	}()
	startup.startDelivery()
	if startup.startsIntakes() {
		defer stopIntakesOnExit(startup.cancel, startup.intakes)
	}
	startup.prepareServer()
	startup.startOutbox(outboxPool)
	startup.startLateBackgroundLoops()
	fullMarginBootTime("serve begin")
	startup.serve()
}
