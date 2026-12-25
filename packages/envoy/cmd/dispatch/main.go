package main

func main() {
	runDispatch(prepareStartup())
}

func runDispatch(startup *startupState) {
	diagnostic9444Mark("runDispatch begin")
	defer startup.stopSignals()
	defer startup.cancel()
	closeStream, closeNATS := startup.connectMessageBus()
	diagnostic9444Mark("runDispatch message bus connected")
	defer closeNATS()
	defer closeStream()
	startup.listenWhileStarting()
	defer startup.stopEarlyHTTP()
	startup.openDatabase()
	diagnostic9444Mark("runDispatch database opened")
	startup.prepareServices()
	startup.prepareServiceTokens()
	diagnostic9444Mark("runDispatch services prepared")
	startup.configureRuntime()
	defer startup.gitHubCalls.ReceiptStream().Close()
	startup.openLeasePool()
	startup.reserveLeases()
	diagnostic9444Mark("runDispatch leases reserved")
	if !startup.buildAppContext() {
		return
	}
	if !startup.registerBeforeLoops() {
		return
	}
	diagnostic9444Mark("runDispatch app registered")
	startup.startIssuers()
	outboxPool := startup.openOutboxPools()
	startup.configureWakes()
	startup.startStoreLoops()
	closePrivateProjects := startup.startPrivateProjects()
	diagnostic9444Mark("runDispatch store loops and private projects started")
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
	diagnostic9444Mark("runDispatch server prepared")
	startup.startOutbox(outboxPool)
	startup.startLateBackgroundLoops()
	diagnostic9444Mark("runDispatch begin serving")
	startup.serve()
}
