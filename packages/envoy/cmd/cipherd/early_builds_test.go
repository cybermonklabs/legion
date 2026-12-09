package main

import (
	"slices"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// waitCipherdEarlyBuilds is set by TestMain before it runs tests. The outage joins all selected
// builds so none competes with its timing checks.
var waitCipherdEarlyBuilds func()

// startCipherdEarlyBuilds starts the named build-cost, outage, multiprocess and stress rows' builds.
// Other isolated consumers still build on demand. The outage needs its tagged binaries at once;
// ordinary CLI users keep their niced, untagged build. The outage alone starts neither that CLI
// nor the ordinary broker. The outage joins every selected build before its setup; TestMain also
// runs the returned wait before cmdtest.Run removes the binaries.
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
		"TestARereadOfAGitHubAppSourceDropsItsProfilesTokensOnlyWhenItMovedItsValue",
		"TestARereadOfASecretReachesTheAirlocksProxy",
		"TestARereadOfASourceReachesTheProxysValuesOfEachProfileOfIt",
		"TestSecondPrefixCarriesGrantsAcrossAStoreMove",
		"TestTheBinaryAnswersSignInStatusFromPostgres",
		"TestTheBinaryApprovesASecretOnItsOwnPage",
		"TestTheCompiledBrokerHoldsAHeldPerson",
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
	return slices.ContainsFunc(names, cmdtest.SelectedTopLevel)
}
