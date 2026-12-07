# The envoy_client filter's gate: what job envoy-client reads.
# The approval reader inventory's client cases replay the answers Dispatch's own routes gave,
# which packages/envoy's TestTheApprovalReaderFixturesAreThisBuildsAnswers writes.
APPROVAL_CAPTURED = "`packages/envoy-client/test/approval-readers.ts#captured` reads it"
APPROVAL_T5 = "`packages/envoy-client/src/__tests__/approval-readers.test.ts#baseline HTTP reads tolerate approval additions`"
APPROVAL_DOCUMENTS = "`packages/envoy-client/src/__tests__/approval-readers.test.ts#the baseline v1 document admits added approval members and the closed v2 document refuses them`"
GATE = gate("envoy_client", "envoy-client", reads=reads(
    (".github/actions/pull-test-images/**", at("envoy-client", "Pre-pull the NATS image the credential tests run")),
    ("packages/envoy-client/**", f"{at('envoy-client', 'Typecheck Envoy client')}, test and build in packages/envoy-client"),
    (f"{ENVOY}/scripts/approve/**", at("envoy-client", "Typecheck approve-check's session (bunx tsc --noEmit -p ../envoy/scripts/approve)") + ": packages/envoy/scripts/approve/tsconfig.json compiles session.ts, scan.ts and dispatch-env.ts"),
    ("packages/cipher-client/**", f"{at('envoy-client', 'Typecheck Envoy client')} and its tests compile it; packages/envoy-client/src/broker-credential.ts imports brokerTokenClient from @legion/cipher-client/environment, chooseSignIn from @legion/cipher-client/signins and isFinalRefusal from @legion/cipher-client/token-client"),
    (CONTRACTS_SRC, f"{at('envoy-client', 'Build contracts for Envoy client')}; tsconfig paths @legion/contracts -> ../contracts/src/index.ts"),
    (f"{FIX}/dispatch-targeted-delivery.json", "`packages/envoy-client/src/__tests__/delivery.test.ts#targetedDispatchPayload`, `packages/envoy-client/src/__tests__/dispatch-text.test.ts#every delivery notice and reply hint`"),
    (f"{FIX}/envoy-session-no-interests.json", "`packages/envoy-client/src/__tests__/transport.test.ts#noInterestsFixture`"),
    (f"{FIX}/envelope-without-role.json", "`packages/envoy-client/src/__tests__/transport.test.ts#envelopeWithoutRole`"),
    (f"{FIX}/ask-reply-recipients.json", "`packages/envoy-client/src/__tests__/ask-reply-recipients.test.ts#fixture` reads the copies packages/envoy's TestAnAskReplyIsTheSessionsOwnOnlyForItsAskerAndFollowers writes, and the test renders each"),
    (f"{FIX}/dispatch-public-url.json", "`packages/envoy-client/src/__tests__/dispatch-config.test.ts#publicUrlFixture`"),
    ("packages/contracts/schemas/dispatch-openapi.json", "`packages/envoy-client/test/route-answers.ts#document` reads the OpenAPI document the server generates: `packages/envoy-client/src/__tests__/dispatch-write-rows.test.ts#CASES` drives every keyed write of the client against each 2xx answer it declares, the other tests' stubs of a keyed write serve its route's answer through routeAnswer, and " + APPROVAL_DOCUMENTS + " holds each captured approval answer to it through answerErrors"),
    ("packages/contracts/schemas/dispatch-openapi-v2.json", "`packages/envoy-client/test/route-answers.ts#versionOf` reads it for " + APPROVAL_DOCUMENTS + ": answerErrors holds each captured answer of a route under /api/v2/ to it"),
    (f"{FIX}/approval-readers/v1-artifact.json", f"{APPROVAL_CAPTURED} for {APPROVAL_T5} and {APPROVAL_DOCUMENTS}"),
    (f"{FIX}/approval-readers/events.json", f"{APPROVAL_CAPTURED} for {APPROVAL_T5}, {APPROVAL_DOCUMENTS} and "
                                            "`packages/envoy-client/src/__tests__/delivery.test.ts#the review events Dispatch's event log answered`, "
                                            "which renders its own_approved, carried_approved and changes_requested events"),
    (f"{FIX}/approval-readers/write-answers.json", f"{APPROVAL_CAPTURED} for {APPROVAL_DOCUMENTS} and "
                                                   "`packages/envoy-client/src/__tests__/dispatch-write-rows.test.ts#review and approval answers retain unknown additive members`, "
                                                   "which reads them as the answers the keyed writes take"),
    *[(f"{FIX}/approval-readers/{name}", f"{APPROVAL_CAPTURED} for {APPROVAL_DOCUMENTS}")
      for name in ("v1-artifact-trees.json", "v1-reviews.json", "v2-artifact.json", "v2-reviews.json")],
    ("packages/contracts/testdata/approval-readers.json", "`packages/envoy-client/test/approval-readers.ts#deployedApprovalReaders` reads the approval reader inventory for "
                                                          "`packages/envoy-client/src/__tests__/approval-readers.test.ts#every deployed envoy-client file that parses the approval shapes is an entry's`, "
                                                          "which scans envoy-client/src"),
    (f"{FIX}/session-grant.json", "`packages/envoy-client/test/nats-server.ts#sessionGrantFixture` imports it for sessionGrantConfig, which src/__tests__/session-reply-grant.test.ts runs"),
    (f"{FIX}/dispatch-frame-property.json", "`packages/envoy-client/src/__tests__/dispatch-frame-property.test.ts#fixture` reads it: renders the generated frames packages/envoy's TestEdgeFrameVerdictOnGeneratedDispatchFrames records"),
    (f"{FIX}/dispatch-frame-verdicts.json", "`packages/envoy-client/src/__tests__/dispatch-payload-reader.test.ts#verdicts` reads it: renders every payload of readDispatchPayload's verdicts, which packages/envoy's TestDispatchPayloadIsEventAgreesWithTheHostsReading reads too"),
    (f"{ENVOY}/internal/dispatch/api/testdata/**", "`packages/envoy-client/src/__tests__/askgate-new-asks.test.ts#table` and `packages/envoy-client/src/__tests__/askgate-new-asks.test.ts#an insert opens the ask blocks the Dispatch server adds for it` reads the Dispatch server's table of decision-block inserts, which packages/envoy/internal/dispatch/api's TestDocumentEditAdviceCountsTheAskBlocksTheEditAdded reads too"),
    (f"{ENVOY}/internal/dispatch/api/testdata/status-change/*.json", "`packages/envoy-client/src/__tests__/dispatch-status-rule.test.ts#fixture` reads each of them under `packages/envoy-client/src/__tests__/dispatch-status-rule.test.ts#FIXTURES`: the answers of POST /api/v1/issues/{key}/status-change that packages/envoy/internal/dispatch/api's TestStatusChangeAnswersMatchTheirFixtures writes, which the test's fake Dispatch answers with"),
    ("skills/**", "`packages/envoy-client/src/__tests__/dispatch-advice.test.ts#every skill section a notice cites is a heading of that skill` reads skills/<skill>/SKILL.md for every skill a notice cites"),
    (TEST_FIXTURES_SRC, "packages/envoy-client/src/__tests__ import @legion/test-fixtures"),
    ("docs/site/src/content/docs/dispatch/for-agents.md", "`packages/envoy-client/src/__tests__/plans-command.test.ts#the guide for agents' Plans row states the contract's scale` and `packages/envoy-client/src/__tests__/plans-command.test.ts#REPO_ROOT` reads it: the guide for agents' Plans row, held to the contract's rating scale"),
    (f"{ENVOY}/internal/bus/testdata/private-stream-subjects.json", "`packages/envoy-client/src/__tests__/stream-topics.test.ts#a topic reaching a private stream subject is the listener's rule, case for case` and `packages/envoy-client/src/__tests__/stream-topics.test.ts#SHARED_CASES` reads the listener's own cases by relative path, which packages/envoy/internal/bus's TestReachesPrivateStreamSubjectBoundsInterests reads too"),
) + dispatch_api_types(at("envoy-client", "Typecheck Envoy client")) + bun_job("envoy-client")
  + bun_test_run("envoy-client", "Test Envoy client"))
