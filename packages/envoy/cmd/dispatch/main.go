package main

func main() {
	startup := prepareStartup()
	defer startup.cancel()
	// End the watch while its publisher can still delete the consumer, then close the
	// agent-stream connection, then the publisher, including on a boot return.
	closeStream, closeNATS := startup.connectMessageBus()
	defer closeNATS()
	defer closeStream()
	startup.openDatabase()
	startup.prepareServices()
	restoreDecidedWordings(startup.ctx, startup.documentService, decidedWordingRestoreTimeout)
	fillReviewContentHashes(startup.ctx, startup.database.Pool, reviewContentHashFillTimeout)
	startup.startServiceTokens()
	startup.configureRuntime()
	// Deferred before the later cleanup defers so an installation-token client cannot send
	// after the receipt stream closes, including on a boot return before the server starts.
	defer startup.gitHubCalls.ReceiptStream().Close()
	startup.openLeasePool()
	startup.reserveLeases()
	if !startup.buildAppContext() {
		return
	}
	startup.startOutbox()
	startup.configureWakes()
	startup.startStoreLoops()
	closeWatch := startup.startGitHubLoops()
	defer closeWatch()
	waitIntakes := startup.startDelivery()
	if startup.natsClient != nil {
		// A stop or panic before serving bypasses shutdown; after shutdown waits for the
		// intakes, this returns at once.
		defer stopIntakesOnExit(startup.cancel, waitIntakes)
	}
	startup.prepareServer()
	startup.startLateBackgroundLoops()
	startup.serve()
}
