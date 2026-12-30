package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/sjawhar/envoy/eventline"
)

var (
	eventMarkIntervalBuild string
	holdLinesBuild         string
	stopGraceBuild         string
	serveFailureBuild      string
	holdStopBuild          string
)

type buildOptions struct {
	marks        []eventline.Option
	holdLines    bool
	grace        time.Duration
	serveFailure bool
	holdStop     bool
}

func buildSettings() (buildOptions, error) {
	build := buildOptions{grace: stopGrace}
	if eventMarkIntervalBuild != "" {
		every, err := time.ParseDuration(eventMarkIntervalBuild)
		if err != nil || every <= 0 {
			return buildOptions{}, fmt.Errorf("main.eventMarkIntervalBuild=%q is no duration above zero", eventMarkIntervalBuild)
		}
		build.marks = append(build.marks, eventline.MarkEvery(every))
	}
	var err error
	if build.holdLines, err = buildSwitch("holdLinesBuild", holdLinesBuild); err != nil {
		return buildOptions{}, err
	}
	if stopGraceBuild != "" {
		grace, err := time.ParseDuration(stopGraceBuild)
		if err != nil || grace <= 0 || grace >= stopGrace {
			return buildOptions{}, fmt.Errorf("main.stopGraceBuild=%q is no duration above zero and under stopGrace (%s)", stopGraceBuild, stopGrace)
		}
		build.grace = grace
	}
	if build.serveFailure, err = buildSwitch("serveFailureBuild", serveFailureBuild); err != nil {
		return buildOptions{}, err
	}
	if build.holdStop, err = buildSwitch("holdStopBuild", holdStopBuild); err != nil {
		return buildOptions{}, err
	}
	return build, nil
}

func buildSwitch(name, value string) (bool, error) {
	if value != "" && value != "on" {
		return false, fmt.Errorf("main.%s=%q is not on", name, value)
	}
	return value == "on", nil
}

func mustBuildSettings() buildOptions {
	build, err := buildSettings()
	if err != nil {
		slog.Error("dispatch: read the build's settings", "error", err)
		os.Exit(1)
	}
	return build
}

const outsideTurnLine = "dispatch: a transaction waited for an owner's lock outside its turn"

func main() {
	build := mustBuildSettings()
	logOutsideTurns()
	if len(os.Args) > 1 {
		os.Exit(subcommandMain(os.Args[1:], build.marks))
	} else {
		serveDispatch(build)
	}
}

func serveDispatch(build buildOptions) {
	startup := prepareStartup(build)
	startup.startEventLines()
	defer startup.lines.StopLog()
	runDispatch(startup)
}

func subcommandMain(args []string, marks []eventline.Option) int {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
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
	defer startup.reportStopEnded()
	defer startup.stopSignals()
	defer startup.cancel()
	defer startup.stopping.wait("access lines", startup.startAccessLines())
	closeStream, closeNATS := startup.connectMessageBus()
	defer startup.stopping.wait("NATS connections", closeNATS)
	defer startup.stopping.wait("NATS connection of the agent stream", closeStream)
	startup.listenWhileStarting()
	defer startup.stopEarlyHTTP()
	startup.openDatabase()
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
		defer stopIntakesOnExit(startup.cancel, func() { waitAll(startup.intakeStops) })
	}
	startup.prepareServer()
	startup.startOutbox(outboxPool)
	startup.startLateBackgroundLoops()
	startup.serve()
}
