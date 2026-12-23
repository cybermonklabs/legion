package main

// Background work is classified at each start in this command. Woken loops run on a wake,
// retry or due time and may also run at startup. Boot passes and fills start at boot and may
// retry unfinished work without becoming recurring passes. Timers that stay check for work on a recurring
// schedule even without a notification. Held duties keep a renewable hold across passes or
// deliveries. Per-process workers serve one process's own connections or memory. The one-shot
// boot repairs (boot_repairs.go) are boot passes with retries: each runs under a lease of its own
// once the registry of live servers admits the process (a step-on process: once its readiness
// gate opens), until a pass of it reports that it needs no more attempts on this process.
func main() {
	runDispatch(prepareStartup())
}

// runDispatch serves Dispatch from startup, the state prepareStartup resolved, until it stops:
// main's whole run, and the cmd/dispatch test binary's signed-IAP fixture role
// (iap_fixture_entry_test.go), which hands it a startup whose boot reads IAP's keys from a
// loopback key set, the one bootConfig.IAPKeySetURL injection no setting makes.
func runDispatch(startup *startupState) {
	defer startup.stopSignals()
	defer startup.cancel()
	// Defer the watch end and both NATS closes here so a boot return also cleans up what it
	// opened. End the watch while its publisher can still delete the consumer, then close the
	// agent-stream connection, then the publisher.
	closeStream, closeNATS := startup.connectMessageBus()
	defer closeNATS()
	defer closeStream()
	// After the publisher's bounded stream check, a step-on process (DISPATCH_MIGRATE_STEP=on)
	// listens and answers its probes while it waits for release prerequisites. A stop before
	// its gate opens drains that server.
	startup.listenWhileStarting()
	defer startup.stopEarlyHTTP()
	startup.openDatabase()
	startup.prepareServices()
	// Boot pass (unleased).
	if !narrowWideIssueSearch(startup.ctx, startup.database) {
		return
	}
	startup.prepareServiceTokens()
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
	// Stop the rate publisher once serving has stopped, after the HTTP drain and the intakes' stop
	// (deferred below, so run before this), and join it before closing its NATS connection. Its
	// final flush ends by the serving exit deadline (githubrateevents.Config.StopBy), and within
	// githubrateevents.ShutdownGrace on a stop before serving began.
	defer func() {
		startup.cancel()
		startup.stopGitHubRate()
	}()
	waitIntakes := startup.startDelivery()
	if startup.natsClient != nil {
		// A stop before serving (the admission wait in serve, below) returns without shutdown, and
		// a panic before serving unwinds past it, so the intakes are stopped here too; after
		// shutdown has waited for them, this returns at once.
		defer stopIntakesOnExit(startup.cancel, waitIntakes)
	}
	startup.prepareServer()
	startup.startOutbox(outboxPool)
	startup.startLateBackgroundLoops()
	startup.serve()
}
