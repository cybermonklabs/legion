package main

import (
	"log/slog"
	"time"
)

func bootProfile(phase string) {
	slog.Info("INFRA9852_BOOT", "phase", phase, "since_start_ms", time.Since(processStarted).Milliseconds())
}

func main() {
	runDispatch(prepareStartup())
}

func runDispatch(startup *startupState) {
	defer startup.stopSignals()
	defer startup.cancel()
	bootProfile("preflight-ready")
	closeStream, closeNATS := startup.connectMessageBus()
	bootProfile("message-bus-ready")
	defer closeNATS()
	defer closeStream()
	startup.listenWhileStarting()
	defer startup.stopEarlyHTTP()
	startup.openDatabase()
	bootProfile("database-ready")
	startup.prepareServices()
	startup.prepareServiceTokens()
	startup.configureRuntime()
	bootProfile("runtime-configured")
	defer startup.gitHubCalls.ReceiptStream().Close()
	startup.openLeasePool()
	startup.reserveLeases()
	if !startup.buildAppContext() {
		return
	}
	bootProfile("application-context-ready")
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
	bootProfile("server-prepared")
	startup.startOutbox(outboxPool)
	startup.startLateBackgroundLoops()
	bootProfile("before-serve")
	startup.serve()
}
