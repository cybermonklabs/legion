package main

func main() {
	runDispatch(prepareStartup())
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
	defer startup.stopCommitStamps()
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
