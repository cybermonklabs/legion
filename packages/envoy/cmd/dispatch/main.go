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

type buildOptions struct {
	marks                []eventline.Option
	holdLines            bool
	limits               delivery.IntakeLimits
	grace                time.Duration
	serveFailure         bool
	holdStop             bool
	githubRateFirstAfter time.Duration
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
	if githubRateFirstAfterBuild != "" {
		after, err := time.ParseDuration(githubRateFirstAfterBuild)
		if err != nil || after <= 0 {
			return buildOptions{}, fmt.Errorf("main.githubRateFirstAfterBuild=%q is no duration above zero", githubRateFirstAfterBuild)
		}
		build.githubRateFirstAfter = after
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

func main() {
	build := mustBuildSettings()
	if len(os.Args) > 1 {
		os.Exit(subcommandMain(os.Args[1:], build.marks))
	} else {
		serveDispatch(build)
	}
}

func serveDispatch(build buildOptions) {
	startup := prepareStartup(build)
	if startup.holdLines {
		holdStandardError()
	}
	startLines(startup.marks)
	if startup.holdLines {
		os.Stderr = os.Stdout
	}
	defer startup.lines.StopLog()
	runDispatch(startup)
	if startup.holdLines {
		fmt.Fprintf(os.Stdout, "time=%s level=INFO msg=%q\n", time.Now().UTC().Format(time.RFC3339Nano), stopEndedLine)
	}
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
	defer closePrivateProjects()
	stopGitHubLoops := startup.startGitHubLoops()
	defer func() {
		startup.cancel()
		stopGitHubLoops()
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
