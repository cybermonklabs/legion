package main

func main() {
	runDispatch(prepareStartup())
}

// runDispatch serves Dispatch from startup, the state prepareStartup resolved, until it stops:
// main's whole run, and the cmd/dispatch test binary's signed-IAP fixture role
// (iap_fixture_entry_test.go), which hands it a startup whose boot reads IAP's keys from a
// loopback key set, the one bootConfig.IAPKeySetURL injection no setting makes.
func runDispatch(startup *startupState) {
	defer startup.cancel()
	// Defer the watch end and both NATS closes here so a boot return also cleans up what it
	// opened. End the watch while its publisher can still delete the consumer, then close the
	// agent-stream connection, then the publisher.
	closeStream, closeNATS := startup.connectMessageBus()
	defer closeNATS()
	defer closeStream()
	startup.openDatabase()
	startup.prepareServices()
	restoreDecidedWordings(startup.ctx, startup.documentService, decidedWordingRestoreTimeout)
	fillReviewContentHashes(startup.ctx, startup.database.Pool, reviewContentHashFillTimeout)
	startup.startServiceTokens()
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
	startup.configureWakes()
	startup.startStoreLoops()
	startup.startGitHubLoops()
	waitIntakes := startup.startDelivery()
	if startup.natsClient != nil {
		// A stop before serving (the admission wait in serve, below) returns without shutdown, and
		// a panic before serving unwinds past it, so the intakes are stopped here too; after
		// shutdown has waited for them, this returns at once.
		defer stopIntakesOnExit(startup.cancel, waitIntakes)
	}
	startup.prepareServer()
	// The events outbox starts once the API server is registered (prepareServer, above), whose
	// judgment of a writer's reach it asks of every copy through a stored route
	// (outbox.Deps.WriterReaches): started before it, each such event would back off with an
	// error until registration (TestTheOutboxStartsAfterTheAPIServerIsRegistered).
	startup.startOutbox()
	startup.startLateBackgroundLoops()
	startup.serve()
}
