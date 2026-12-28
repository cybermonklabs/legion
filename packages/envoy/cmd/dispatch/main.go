package main

func main() {
	runDispatch(prepareStartup())
}

func runDispatch(startup *startupState) {
	defer startup.stopSignals()
	defer startup.cancel()
	closeStream, closeNATS := startup.connectMessageBus()
	defer startup.closeExitClients(closeNATS)
	defer closeStream()
	startup.listenWhileStarting()
	defer startup.stopEarlyHTTP()
	startup.openDatabase()
	startup.prepareServices()
	startup.prepareServiceTokens()
	startup.configureRuntime()
	defer startup.closeReceipts()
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
	startup.startPrivateProjects()
	stopGitHubLoops := startup.startGitHubLoops()
	defer func() {
		startup.cancel()
		stopGitHubLoops()
		startup.stopGitHubRate()
	}()
	intakes := startup.startDelivery()
	if startup.startsIntakes() {
		defer stopIntakesOnExit(startup.cancel, intakes)
	}
	startup.prepareServer()
	startup.startOutbox(outboxPool)
	startup.startLateBackgroundLoops()
	startup.serve(intakes)
}
