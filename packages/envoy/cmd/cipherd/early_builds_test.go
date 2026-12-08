package main

import "github.com/sjawhar/envoy/internal/cmdtest"

// startCipherdEarlyBuilds starts the named build-cost, outage and multiprocess rows' builds.
// Other isolated consumers still build on demand. The outage needs its tagged binaries at once;
// ordinary CLI users keep their niced, untagged build. The outage alone starts neither that CLI
// nor the ordinary broker. The returned wait runs before cmdtest.Run removes the binaries.
func startCipherdEarlyBuilds() func() {
	var waits []func()
	plainCLI := selectedCipherdTest(
		"TestAPersonsPodReadsThePersonsAgentSecretWithNoApproval",
		"TestAPersonsPodNamesItsProjectsThroughTheBinaries",
		"TestThePrivateSecretGoesOnlyToTheSessionThatNamesIt",
		"TestRequesterRuleEndToEnd",
		"TestProductionBinariesRefuseTheTestTimeUnit",
	)
	if plainCLI || selectedCipherdTest(
		"TestTheBinaryRefusesAWorkflowRunOfAnotherRef",
		"TestTheBinaryExchangesAWorkflowRunsGitHubToken",
		"TestTheSettingsNameOnlyAnAudienceAMachineCanTradeFor",
		"TestTwoBrokers",
		"TestABrokerFleetDerivesItsRereadRate",
		"TestAFixedSessionNameAcrossARollout",
		"TestARestrictedMembersMachineLoginEnrollsNothing",
	) {
		waits = append(waits, cmdtest.StartBuildAtOnce(brokerCommand()))
	}
	outage := cmdtest.SelectedTopLevel("TestABrokerOutageLongerThanALease")
	if outage || selectedCipherdTest(
		"TestABrokerThatDiesBeforeServingRecordsNoServingBeat",
		"TestBrokerWithTestTimeUnitStartsLocallyAndStillRefusesProduction",
		"TestARestrictedMembersMachineLoginEnrollsNothing",
		"TestATradeNamesOnlyProjectsItsPersonSees",
	) {
		waits = append(waits, cmdtest.StartBuildAtOnce(brokerWithTestTimeUnitCommand()))
	}
	if outage {
		waits = append(waits, cmdtest.StartBuildAtOnce(agentSecretsWithTestTimeUnitCommand()))
	}
	if plainCLI {
		waits = append(waits, cmdtest.StartBuild(agentSecretsCommand()))
	}
	return func() {
		for _, wait := range waits {
			wait()
		}
	}
}

func selectedCipherdTest(names ...string) bool {
	for _, name := range names {
		if cmdtest.SelectedTopLevel(name) {
			return true
		}
	}
	return false
}
