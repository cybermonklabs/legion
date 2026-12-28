package main

import (
	"log/slog"
	"os"
	"runtime"
	"time"
)

func mpChildPhase(name string, began time.Time) {
	if os.Getenv("MP_BENCH_CHILD") == "" {
		return
	}
	slog.Info("mp_phase_child", "stage", name, "start_ns", began.UnixNano(), "duration_ns", time.Since(began).Nanoseconds(),
		"gomaxprocs", runtime.GOMAXPROCS(0), "numcpu", runtime.NumCPU(), "arm", os.Getenv("MP_BENCH_CHILD"))
}

func mpChildPhases() func(string) {
	prev := time.Now()
	return func(name string) {
		mpChildPhase(name, prev)
		prev = time.Now()
	}
}

func main() {
	started := time.Now()
	startup := prepareStartup()
	mpChildPhase("prepare-startup", started)
	runDispatch(startup)
}

func runDispatch(startup *startupState) {
	phase := mpChildPhases()
	defer startup.stopSignals()
	defer startup.cancel()
	closeStream, closeNATS := startup.connectMessageBus()
	phase("connect-message-bus")
	defer closeNATS()
	defer closeStream()
	startup.listenWhileStarting()
	defer startup.stopEarlyHTTP()
	startup.openDatabase()
	phase("open-database")
	startup.prepareServices()
	phase("prepare-services")
	startup.prepareServiceTokens()
	startup.configureRuntime()
	defer startup.gitHubCalls.ReceiptStream().Close()
	startup.openLeasePool()
	startup.reserveLeases()
	phase("tokens-runtime-leases")
	if !startup.buildAppContext() {
		return
	}
	phase("app-context")
	if !startup.registerBeforeLoops() {
		return
	}
	phase("registry-before-loops")
	startup.startIssuers()
	phase("start-issuers")
	outboxPool := startup.openOutboxPools()
	startup.configureWakes()
	startup.startStoreLoops()
	closePrivateProjects := startup.startPrivateProjects()
	defer closePrivateProjects()
	stopGitHubLoops := startup.startGitHubLoops()
	phase("pools-wakes-store-github")
	defer func() {
		finished := time.Now()
		startup.cancel()
		stopGitHubLoops()
		startup.stopGitHubRate()
		mpChildPhase("stop-github-loops", finished)
	}()
	waitIntakes := startup.startDelivery()
	phase("start-delivery")
	if startup.natsClient != nil {
		defer stopIntakesOnExit(startup.cancel, waitIntakes)
	}
	startup.prepareServer()
	phase("prepare-server")
	startup.startOutbox(outboxPool)
	startup.startLateBackgroundLoops()
	phase("outbox-and-background")
	startup.serve()
}
