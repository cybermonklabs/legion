"""The groups of //packages/envoy/cmd/listener's top-level tests that its targets run apart.

Each group runs in parts that share the listener_test race binary. listener_test runs every
other case across its own shards, except the cases that BUILD.bazel reserves for other targets.
The parts subdivide a group by position, without maintaining another per-part list.
"""

load("//bazel/go:defs.bzl", "anchored", "go_test_part")
load("//bazel/go:test_pipeline.bzl", "part_names", "parts_suite")

def listener_test_parts(name, cases, parts, services = None, case_caps = None, **kwargs):
    parts_suite(name, parts)
    for index, label in enumerate(part_names(name, parts)):
        go_test_part(
            name = label,
            case_caps = case_caps,
            of = "listener_test",
            args = ["-test.run", anchored(cases[index::parts])],
            services = services,
            shared = True,
            **kwargs
        )

GROUP1 = [
    "TestABatchFailureAnswersItsOwnStatusWithWhatItWrote",
    "TestAGitHubCIDeliveryAnswersAFrozenBusInsideTheRecordWait",
    "TestAGitHubDeliveryWhoseBodyArrivesOverMoreThanTenSecondsIsPublished",
    "TestALegionAgentRegistryWhoseFirstOpenFailsServesOnceItsRetryOpensIt",
    "TestAListedGoogleIdentityIsAdmitted",
    "TestAListenerSettlesWholeSuitesWithoutVerificationOnlyWithVerifyOff",
    "TestAListenerStartKeepsAThreeCopyStreamsCopiesByteLimitAndIDAsItCorrectsTheStream",
    "TestAListenerWithAGitHubRouteSettlesTheCIBucket",
    "TestANewKeyIDDuringASlowReadIsAnswered503",
    "TestAPIAuth",
    "TestAPIAuthAnswers503WhenTheBrokerCannotBeReached",
    "TestAPIAuthAnswers503WhenTheSpentProofStoreCannotAnswer",
    "TestAPIAuthDoesNotRetryADPoPPresentationAsABearer",
    "TestAPIAuthLeavesARequestWithNoTokenToTheRuleItAlwaysHad",
    "TestAPIAuthReadsOnlyTheDPoPSchemeAsABrokerToken",
    "TestAPIAuthRefusesAHeldBrokerToken",
    "TestAPIAuthRefusesANarrowedTokenOfEveryKindOnEveryV1Route",
    "TestAPIAuthRefusesAReplayedProof",
    "TestAPIAuthRefusesAnAuthItCannotServe",
    "TestAPIAuthRefusesAnExpiredStanding",
    "TestAPIAuthRefusesHostsAnUnauthenticatedListenerDoesNotServe",
    "TestAPIAuthValidatesV1BodyContentType",
    "TestAPIAuthWithNoBrokerSettingIsTheListenerItAlwaysWas",
    "TestAProjectedTokenOfASlowIssuerIsAnsweredWithinTheWriteDeadline",
    "TestAShutdownWaitReadsWorkThatEndedAsEndedWhenItsContextHasEndedToo",
    "TestASilentCutRewatchesTheCachesWithNoErrorLine",
    "TestAV1BodyIsJudgedByItsDecodeAndTheReadOfItsRest",
    "TestAdmissionWarningsCountConcurrentAdmissions",
    "TestAnIdentityTokenOfASilentIssuerIsAnswered503",
    "TestAnUnsignedWebhookBodyIsRefusedBeforeItIsParsed",
    "TestBrokerTokensRefuseABusWithNoJetStream",
    "TestCIVerifySettingIsOnOrOffAndRefusesAnythingElse",
    "TestCheckSelfHealth_ClosedConnReturnsError",
    "TestClosingALegionAgentRegistryDoesNotWaitForAnOpenUnderWay",
    "TestDependencyHealthStatus",
    "TestDescribeListenerAPIAuth",
    "TestFullMux_StartingState",
    "TestHealthzAnswersAHookStallPastTheRepairGrace",
    "TestHealthzAnswersAJetStreamThatStoppedAnsweringInsideItsBudget",
    "TestHealthzAnswersStartingUntilTheListenerIsReady",
    "TestHealthzReadyzAnswers503UntilTheV1GateOpens",
    "TestHealthzReadyzAnswers503WhileTheBusIsDownAndServingOnceItIsBack",
    "TestIsValidRole",
    "TestLegionAgentBatchRouteRecordsEveryEntry",
    "TestLegionAgentRoutesRefuseMovingASession",
    "TestListenerOnPortZeroLogsThePortTheKernelChose",
    "TestListenerRefusesAPortThatIsNotItsInheritedSocketsPort",
    "TestListenerRefusesAnInheritedSocketOnEveryInterfaceWithoutCredentials",
    "TestOIDCAccountsLimitTheProjectedTokenBranch",
    "TestResolveListenerBrokerConfig",
    "TestResolveListenerGoogleConfig",
    "TestResolveListenerOIDCAccounts",
    "TestResolveListenerOIDCConfig",
    "TestRunSelfHealthMonitor_DoesNotTerminateOnSustainedConnectedTransientFailure",
    "TestRunSelfHealthMonitor_KeepsADisconnectedListenerRunning",
    "TestRunSelfHealthMonitor_RetriesPastTransientFailures",
    "TestRunSelfHealthMonitor_ShutdownCutRebuildLogsNoError",
    "TestSlackURLVerificationIsAnsweredOnlyOnceItsSignatureChecks",
    "TestStartingGateLogsEachRefusedRequest",
    "TestStartingGate_Closed_Returns503",
    "TestTheHealthzIssuerFieldsNeverDecideTheAnswer",
    "TestTheListenerBinaryRefusesAnAccountListThatNamesNoAccount",
    "TestTheListenerRefusesAGhostWisprWebhookAtItsStart",
    "TestTheListenerServesWhileItsIssuersCannotBeDiscovered",
    "TestTheListenerStartConnectsOnceTheServersHaveReloaded",
    "TestTheListenerStartWaitsOutACredentialRefusal",
    "TestTheListenerStartsOverKeysAnEarlierListenerStored",
    "TestTheListenerStatesItsWebhookBodyBudgetAtItsStart",
    "TestTheRouteLabelIsAPatternNeverAPath",
    "TestTheRouteLabelStaysBoundedForUnusualRequests",
    "TestTheStartsLastLineNamesTheCredentialOnlyAfterARefusal",
    "TestThermoOpsListenerConfigAllowsExplicitWidening",
    "TestThermoOpsListenerConfigDefaultsToLoopback",
    "TestTopicPrefix",
    "TestWithEveryWebhookProviderEnabledGhostWisprAnswers404",
]

GROUP3 = [
    "TestACopiedBucketDeletedUnderARunningListenerStaysMissing",
]

GROUP4 = [
    "TestABodyPastTheHubsMaxPayloadIsStoredAsOneMarker",
    "TestABucketDeletedBetweenTheStartsWaitAndItsOpenHoldsTheStart",
    "TestABucketStaysMissingThroughAFailedReadUntilAReadFindsIt",
    "TestAFullCILaneDropsItsOldestMessageAndKeepsOneCopyOfADelivery",
    "TestALegionAgentRegistryWhoseMoveToANewConnectionFailsOpensAgainOnTheLatest",
    "TestAListenerUsesADifferingCIStreamAsItIsAndLogsTheDifference",
    "TestAStartWaitsThroughARequiredBucketGrantBackoff",
    "TestAWorkflowJobTheCILaneCannotStoreIsAnswered5xx",
    "TestListenerLogsFromOtherPackagesKeepTheirHandlers",
    "TestTheListenersNATSClientReportsASilentCutWithinSeconds",
    "TestTheStartTimeGaugeIsTheProcessStart",
    "TestTheWebhookListenerStoresEachWorkflowRunOnceOnTheCILane",
]
