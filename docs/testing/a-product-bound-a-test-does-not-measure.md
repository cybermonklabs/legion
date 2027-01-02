# A product bound a test does not measure

A remote can accept a request and never answer, so product code bounds issuer IO.
`packages/envoy/internal/oidc` bounds each discovery attempt by `discoveryAttemptTimeout` (10 s), each code exchange, refresh request and revocation by `TokenTimeout` (10 s), and each key-set read by `Keys.FetchTimeout` (10 s by default).
The listener bounds its identity check by `identityBudget` (4 s), so an unavailable issuer produces a 503 before the server's write deadline.
`packages/envoy/internal/ciphertoken` bounds each introspection of a broker token by `introspectTimeout` (5 s), so a broker that cannot be reached produces a 503 `BROKER_UNAVAILABLE`.
Dispatch's DPoP proof store (`packages/envoy/internal/dispatch/store/dpopreplay`) bounds each spend of a proof by `proofSpendTimeout` (2 s), so a proof store that does not answer produces a 503 `PROOF_STORE_UNAVAILABLE`.
Dispatch's listener client (`packages/envoy/internal/dispatch/envoy`) ends each call to the Envoy listener `CallWindow` (5 s) after it starts, so a quiet listener is a receipt timeout; a test that holds a call at its stand-in listener must not mistake a slow machine for a quiet listener.
The claim lease on a delivery attempt (`model.DeliveryClaimLapse`, a minute) rests on that window: nothing renews a claim while its one try is held, and once the claim has lapsed the delivery sweep sends the attempt again.
A test that measures an issuer's or a broker's answer, not these bounds, must not mistake a slow local issuer or stub broker for an outage.

- Give `oidc.WithWaitArm(testwait.BoundArm(t))` to `NewCodeFlow`, `NewCodeFlowOn`, `NewLazyVerifier`, `NewVerifierSet`, `NewKeys`, `NewKeysAt`, `NewIssuerSet` and `CheckClient` when they read the test's own issuer.
  The arm replaces each IO bound with the test's absolute wall-clock give-up (`testwait.GiveUpAt`).
  Build an armed client on `oidc.NewArmedTransport`, whose doc says how long the arm holds.
  A transport that records a form or response wraps that armed transport, so it keeps the arm.

- `DiscoveredVerifier` takes the same option for the listener's outer identity budget (`LazyVerifier.WaitWithin`), but does not change separately constructed keys.
  Arm those keys with `NewKeys` too.
  Eager discovery uses `testwait.Context(t)` when the test does not measure caller-context behavior.
  A verifier that needs a fake token-expiry clock uses `NewWithKeysOn` with these armed keys; `NewOn` has no wait-arm option.
  `New` has no wait-arm option either: build with `NewKeys` and `NewWithKeys`.
  The `NewIAPVerifier` constructors inherit their key source's arm from `NewKeysAt`.

- A test that reads its own issuer through the listener's binary builds it with `-X main.identityGiveUpBuild=none`: `armedListenerBinary` in `packages/envoy/cmd/listener`, and the armed builds of `infra/gcp` and `loadtest`, each of which `cmd/listener/BUILD.bazel` declares for Bazel.
  Both of the binary's verifiers then wait on the issuer with no end of their own, in place of each read's 10 s and `identityBudget`, so the test's request, made on `testwait.Context(t)`, is what gives up.
  The listener's 10 s write deadline still cuts off an answer written later than that, so an issuer delay a test forces stays under it.
  A listener that must answer an unreachable issuer's token 503 at `identityBudget` stays on an unarmed build, as does `TestTheListenerServesWhileItsIssuersCannotBeDiscovered`, whose answers the write deadline decides.

- The broker's approval page builds its own code flow: `approval.Config.WaitArm` carries a test's arm to it, and `ciphertest.NewApprovalPage` gives it `testwait.BoundArm(t)`.
  `cmd/cipherd`'s `checkSignInClient` takes the arm of its discovery and code request as a parameter.
  Production leaves both nil.

- The broker's Kubernetes identity provider reads its clusters' issuers itself, through an `oidc.NewIssuerSet` of its own, and never reads through the key source its boot hands it.
  Give the test's arm to `kubernetes.Config.WaitArm` where a test builds the provider with `kubernetes.New`, and to `boot.Settings.WithWaitArm` on the settings `boot.Load` answered where it builds the provider through `boot.Open`.
  The arm then reaches each discovery attempt, key-set read and `IssuerSet.Boot` try of those issuers.
  `ciphertest.NewRig`'s doc names each bound it moves to the test's give-up.

- Give `ciphertoken.Options.WaitArm` an arm that ends each introspection at the later of its own bound and the test's give-up when a verifier built in a test asks that test's stub broker (`ciphertokentest.StubBroker`), as `StubBrokerTokens` in `internal/dispatch/api/apitest` does with `StubBrokerArm`.
  Do not give it `testwait.BoundArm(t)`: that arm ends each introspection at the give-up alone, so each request with a broker token that needs a fresh introspection after the give-up gets 503 `BROKER_UNAVAILABLE` at once from a stub broker that answers.
  When an introspection runs out on `StubBrokerArm`, the verifier's error carries `the test binary is out of time for a broker token`.
  A verifier's default client has no `Client.Timeout`; the arm holds through the read of the answer's body and is released when the introspection returns.
  `TestAnUnarmedIntrospectionEndsAtFiveSecondsBeforeALateBrokerAnswers` keeps the bound itself, with no arm.

- Build the DPoP proof store with `dpopreplay.NewArmedDPoPProofs(pool, testwait.BoundArm(t))` when a test spends proofs on its own database and does not measure `proofSpendTimeout`, as `newAgentBearerRigWithCheck` in `internal/dispatch/routes` does.
  The arm replaces the 2 s bound with the test's give-up, so a slow machine is not answered as a store that does not answer.
  `StubBrokerTokens` in `internal/dispatch/api/apitest`, the delegation and person-identity rigs in `apitest/testserver`, and the judge fixture in `api/tests/writes` give the store `apitest.StubBrokerArm(t)` instead, which ends each spend at the later of the 2 s bound and the test's give-up, so a request after the give-up still has its 2 s.
  `TestTheSpendGivesUpAtItsTimeout` and the held-lock case of `TestAProofStoreThatHangsRefusesWithinItsBound` keep the bound itself, with `dpopreplay.NewDPoPProofs`.

- Dispatch's own verifier (`brokerTokenVerifier` in `packages/envoy/cmd/dispatch`) arms both of those waits, the introspection and the proof's spend, from `DISPATCH_TEST_BROKER_TOKEN_GIVE_UP` (`brokerTokenGiveUpArm`).
  Give a Dispatch process that a test starts `DISPATCH_TEST_BROKER_TOKEN_GIVE_UP`, the written form of `clock.DeadlineAt(testwait.GiveUpAt(t))`, when the process checks broker tokens against the test's own stub broker and database, as `auth_series_multiprocess_test.go` does.
  An in-process test that builds the verifier from a `bootConfig` calls `giveUpBrokerTokenAt` instead, as `TestDispatchReadsItsProofOrigins` does: only a file with the `testhooks` tag can name the field `BrokerTokenGiveUp`.
  The production build refuses the setting, and a released build older than the setting keeps both bounds.

- Give `secrets.SlackLogin.WaitArm` an arm when a test of the minter's answers runs it against the test's own stand-in Slack and database, as `newSlackFixture` in `packages/envoy/internal/cipher/secrets` does with `slackFixtureArm`.
  That arm ends each span at the later of the span's own bound and the test's give-up (`testwait.GiveUpAt`), not at the give-up alone as `testwait.BoundArm` does: the retry's decision reads the refresh's deadline (`retryFits`), so a refresh cut short near the end of a run would send no retry where production sends one.
  The arm bounds, each in place of its own span: every attempt of a refresh (`mintAttemptTimeout`, 5 s), the whole refresh (25 s), a wait for another broker's refresh (15 s), each wait for the source's lock (PostgreSQL's `lock_timeout`, 20 s, which an armed wait drops for the arm's context), the settle of a refresh that ended without a pair (5 s), each try of a background store (10 s), the record of a refreshed pair's team and user (5 s), and each auth.test check (5 s, and `mintAttemptTimeout` for its one attempt).
  The claim's two-minute life, on the database's clock, stays unarmed: it outlives a small target's whole 60 s, and the tests of its expiry set it in the database.
  Every other minter's attempts keep `mintAttemptTimeout`, since `mintCall` runs `mintAttempt` with no arm.
  `TestSlackLoginInFlightElsewhereAnswersWithoutACall` gives the wait for another broker's refresh a context that has already ended, and requires the mint to have read it.
  `TestSlackLoginDoesNotRetryHTTP429WhenSourceLockUsesAttemptBudget` runs the refresh's bound on a `clocktest.Fake` it moves, with `Retry.Now` on the fake, and every other span on the fixture's arm.

- Give a Dispatch process that a test starts `DISPATCH_TEST_ENVOY_CALL_DEADLINE`, the written form of `clock.DeadlineAt(testwait.GiveUpAt(t))`, when the test holds a call at its stand-in listener until a fact it waits on, as `TestASendWhoseRequestIsCancelledAfterItsCommitReachesItsRecipient` does.
  The process gives it to its listener client as `envoy.WithCallDeadline`, which a client the test builds itself takes directly: each call's window then ends at the test's give-up, and the transport keeps net/http's default dial and handshake bounds.
  `TestASendsWindowRunsOnTheClientsClock` keeps the window itself, with no deadline.
  A send held past the window can be held past the claim lease too.
  A test whose premise is that only the held send delivers its attempt also gives the process `DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL` at the span left to its give-up, or the longest duration under `-timeout 0`, as that test does (`sweepPastGiveUp`): the maintenance loop and the delivery sweep's loop, which both take that interval, then make no pass before the test gives up.

- Give a Dispatch process that a test starts `DISPATCH_TEST_OIDC_GIVE_UP`, the written form of `clock.DeadlineAt(testwait.GiveUpAt(t))`, when the process reads the test's own issuer, as `cookieSignIn` and `TestAProcessStartedWhileTheSignInIssuerIsDownServesAgentTokensAndSignsInLater` do.
  The process then ends each discovery attempt, key-set read and token request of the OIDC readers it builds (the sign-in flow, the service-account token issuers and Identity-Aware Proxy's key set) at that moment, in place of each one's 10 s bound.
  The same deadline backs `identity.Membership.Clock`, so each refresh of a lapsed sign-in's membership ends at that moment instead of `Membership.Confirm`'s 15 s bound.
  An in-process test that builds those readers from a `bootConfig` calls `giveUpOIDCAt` instead, as `iapBoot` does: only a file with the `testhooks` tag can name the field `OIDCGiveUp`.
  In a build without the tag `giveUpOIDCAt` does nothing, so a test file without the tag compiles in both builds.
  `appContextFor` gives the membership of the identity it builds `clocktest.TimeoutsAtGiveUp(t, clock.Real())`.
  Unset, every read and refresh in the process keeps its own bound.

- A test that cuts a request knows that Dispatch has had the cut while the route's handler runs from the line that `dispatchd-test`, the build with `-tags testhooks`, writes when a request's context ends before its handler returns (`ReportsContextEnd` in `packages/envoy/internal/dispatch/api`).
  No other build writes it.
  The line names the request's method, path and remote address, and no listener send.
  No request sends a delivery itself: its write commits a delivery intent, and the outbox's relay sends it after the commit on a context of its own, in whichever process holds the publisher hold (`relay_intent.go`), so a cut request cannot end that send.
  The one listener send a request makes on its own context is a definition's side question, whose system frame `sendSideQuestion` sends through `sendSystemFrame` (`definitions.go`); a test that cuts such a request and asks whether that send outlives it records the send itself.

- Give Dispatch's `/readyz` and `/healthz` the deadline `clock.DeadlineAt(testwait.GiveUpAt(t))` when a test in the handler's own process wants an answer other than "the database is missing", as `readyzOf` in `packages/envoy/cmd/dispatch` does.
  `readyzHandler`, `healthzHandler` and `dispatchHandler`, which mounts both, take it as a `clock.Deadline`.
  The database ping and the prerequisite reads of `/readyz` (`readyzTimeout`, 1 s) and the schema read of `/healthz` (`store.HealthProbeTimeout`) then end at the give-up, so a slow machine is not answered as a database that does not answer.
  A deployment passes the zero value, which keeps both bounds.
  `TestReadyzRecoversOnTheNextProbeWhileTheTimedOutConnectionIsHeld` keeps the bound of `/readyz` itself, on a `clocktest.Fake`.

- The token-expiry clock is not the wall clock used for IO give-up.
  A fake clock still judges token expiry, confirmation age, retry spacing, timers and backoffs.
  Where an earlier product parent also bounds IO, give that parent the shared adapter `clocktest.TimeoutsAtGiveUp(t, c)`.
  It delegates `WithTimeout` to `testwait.BoundArm` while preserving every other operation of `c`.
  The sign-in membership fixtures use it because `Membership.Confirm` otherwise ends refresh at its own 15 s bound before the armed flow can read the answer.
  A broker test that does not measure those IO bounds gives it to the API server as `api.Deps.Clock` too, which replaces every `WithTimeout` on that clock, not only the route bounds.
  The identity keys deadline is the request's deadline less a reserve, so it follows the armed route bound.
  The exchange's keys deadline is 3 s on the wall clock, which an armed request deadline does not extend, so such a test also sets `oauth.ExchangeConfig.KeysWaitArm` to the test's arm.
  A test of the exchange keys deadline or of a Dispatch read that must not wait the 3 s keeps the arm unset and shortens the bound itself with `oauth.ExchangeConfig.KeysReadLimit`, `oauth.ExchangeConfig.DispatchReadLimit` or, for the hold's ask before the read, `hold.Config.AskTimeout`: only tests set these fields, and the shortened bound still ends on the wall clock.

- The in-process legacy CI-polling fixture also sets `boot.CIReconcilePassDeadline` to `clock.DeadlineAt(testwait.GiveUpAt(t))`: its record writes inherit the pass context, so a writer clock cannot extend the pass's deadline.
  The loop keeps its polling interval and mode-read retry spacing; production keeps its interval-bound pass.

- A server test that counts the CI repair's reads of GitHub gives its server a `DISPATCH_TEST_CI_REPAIR_PASS_LIMIT` that no pass reaches, such as a minute.
  A repair pass otherwise ends one delivery reconcile interval after it starts.
  With a test's short interval on a busy machine, that end can fall between GitHub's answer and its storing, and the next pass then reads the same object again.

- A test that publishes the events a process consumes, as the listener publishes them, does not measure the bus's publish bound either.
  `bus.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real()))` and `bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, clock.Real()))` hold each publish's bound (`PublishBound`, 5 s on the wall clock) to the give-up: `Publish` and a core publish arm it on the client's clock, and a stored publish on the acknowledgement clock.
  `cmd/dispatch`'s `connectEventPublisher` and `cmd/listener`'s `eventPublisherBounds`, which its `connectPublisher` takes, give a client these options; the client of the process under test takes them only in a test that measures none of its bounds.
  A raw nats.go JetStream publish takes `natsgo.Context(testwait.Context(t))`, or its JetStream context `testnats.MaxWait(t)`, in place of the 5 s or 10 s wait it would otherwise have.

- An earlier parent cancellation or deadline still wins.
  Under `-timeout 0`, the arm adds no deadline; the supplied context can still end the call.
  An unset or nil arm leaves production bounds unchanged.

- A test of a bound itself leaves that bound unarmed and moves a fake clock where the product uses one.
  Keep the unarmed refresh-body tests and the listener's silent-issuer and silent-key-set tests: they check that these production limits remain effective.
  A broker test of a route bound, the identity or exchange keys deadline, the member-kind read or the edge health ping keeps the server clock it measures unwrapped and the arm of the bound it measures unset.
  An issuer read the test does not measure can stay armed beside it.

- A test that puts a product's timer on a `clocktest.Fake`, so that a slow machine ends nothing, also keeps that timer from firing early.
  On a clock that nothing moves, a check that something did not happen by itself passes for a product that acts too soon.
  So the test waits until the timer is armed (`AwaitArmedAt`), moves the clock to a nanosecond before the timer is due and checks there, as `TestAStoreWhoseBucketWasMissingOpensWhenToldItIsThere` in `packages/envoy/internal/session` does.
  It gives the timer a time at which nothing else on that clock is due, since `AwaitArmedAt` accepts any timer armed for that moment.
  The clock stays still where the timer would hide what the test checks: `TestSessionRegistry_TTLExpiry` wants `Get` itself to judge the deadline.

- A test that runs the real `cipherd` binary gives it `BROKER_TEST_GIVE_UP`, the written form of a `clock.Deadline` at `wire.OAuthDeadline` (8 s) after `testwait.GiveUpAt(t)`, on the `cipher_test_time_unit` build (`giveUpLine` and `brokerGivingUp` in `cmd/cipherd`'s tests).
  The broker ends its read of a session's mail path 2 s (`exchangeReadReserve`) before the request's deadline.
  So with a deadline at the test's give-up, a token request in the last 2 s before it is answered `try_again`, although the database answers.
  The binary gives that give-up to the approval page's code flow, the sign-in client check, the Google and GitHub key sources, the Kubernetes provider's issuer set (`boot.Settings.WithWaitArm`), the exchange's keys deadline, and the API server's clock, whose `WithTimeout` arms the route bounds, the machine-login page's member-kind read and the edge health ping.
  The same admitted process clock covers the judge's exchange, Dispatch and access-account HTTP clients, the internal token sender, the startup aggregate and both standalone `judge-dispatch-check` invocations.
  Nil keeps the three 10 s `Client.Timeout` values, the sender's 30 s `tradeTimeout` and the startup aggregate's 80 s context.
  Armed clocks receive the same requested 10 s, 30 s and 80 s expressions, but an absolute give-up replaces those spans and `none` adds no deadline.
  The shared Dispatch client also serves judge runs and assignee lookups, so arming it lifts their per-read 10 s guard too.
  The judge's 35 s run budget, its nearer 5 s Dispatch phase and the assignee lookup's own 3 s parent remain.
  An armed caller waiting for a shared token trade or invalidation keeps its own cancellation without canceling the caller that owns the trade.
  The sender's existing two-minute outage-wait fallback applies in place of the unarmed client's 10 s request deadline for an armed `none` caller without a deadline; it does not bound a silent attempt.
  Keep signing, nonce, redirect, response-body cleanup and token, proof, grant and hold lifetimes unchanged.
  Each standalone process declares its own registered development store, such as `BROKER_SECRETS_STORE=memory`, for admission only, without opening it or identifying the remote broker's store.
  With give-up unset, the diagnostic reads no store declaration and keeps normal in-pod use, even with `KUBERNETES_SERVICE_HOST` set.
  Cover exact requested spans with recording or fake clocks, body lifetime and earlier cancellation with held reads, and the unarmed judge-read and assignee-parent bounds separately.
  The 45 s request deadline, the 60 s write timeout and the 30 s boot discovery bound stay.
  Every ordinary build refuses the setting, and every build refuses it on a production store.
  In a cluster every build refuses it too, but for the test-only link `cipherd_test_time_unit_in_cluster` (config's `testGiveUpInCluster`), which a test that starts its broker in a cluster takes (`brokerGivingUpInCluster`).
  A test of one of those bounds starts the ordinary build without the setting, as `TestATokenOfAnIssuerWhoseDiscoveryHangsIsAnswered503OnEveryRoute` does.
  An in-process test that calls `config.Load` and `boot.Open` itself can arm the returned settings with `Settings.WithWaitArm`.
  A shared fixture retains both the selected binary and its give-up environment for every initial, replacement and replica process; callers that measure a bound keep an explicit ordinary binary with no give-up.

- `TestTheBinaryBoundsScalarValidity` authenticates an inactive-token introspection on its restarted serving process before it sets the six-second future-hold deadline.
  This completes the serving process's issuer reads before the measured request without reading the measured person's hold.
  The six-second window, whole-second deadline guard and token-expiry assertions stay unchanged.
  The readiness answer guarantees neither a fresh hold query nor immunity to later cache ageing or process pauses.

- The released-scalar verifier test builds its hold-window candidate with `cipher_test_time_unit` and retains that actual VCS-identified binary and one give-up across all serving starts.
  It clears `BROKER_TEST_SECOND` in its broker environments and authenticates an unrelated inactive-token request before starting the six-second future-hold window.
  The released-producer test also clears `BROKER_TEST_SECOND` and polls an authenticated inactive-token read at a one-second pace after each released-broker start until the broker completes its issuer read (retrying `503 ISSUER_UNAVAILABLE`), without arming that released binary.
  Its released-broker starts use `NoWaitForListening` and wait on `broker listening` and `token exchange`.
  For every release, the released-producer test opts into `projectaccesstest.NewReleasedServer`, so `/api/v2/projects/{key}/membership`, `/api/v1/projects/{key}/membership` and the old `/api/v1/access/projects/{key}` read the same mutable state through one authenticated handler.
  The candidate-broker verifier test uses `NewServer`, which refuses the old routes.
  The released verifier still runs inside that window with its whole-second guard.
  Its `BROKER_TEST_RELEASED_CLIENT` input must name the actual selected release's verifier bundle; a build recipe or matching stamp alone proves no executable provenance.
