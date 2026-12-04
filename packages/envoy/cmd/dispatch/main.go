// Command dispatch serves the Dispatch dashboard and API, signs people in through a Cognito
// sign-in pool or with Google directly, and reads GitHub for the web app as the GitHub App.
package main

func main() {
	startup := prepareStartup()
	defer startup.cancel()
	closeStream, closeNATS := startup.connectMessageBus()
	defer closeNATS()
	defer closeStream()
	startup.openDatabase()
	startup.prepareServices()
	startup.configureRuntime()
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
		defer stopIntakesOnExit(startup.cancel, waitIntakes)
	}
	startup.prepareServer()
	startup.startLateBackgroundLoops()
	startup.serve()
}
