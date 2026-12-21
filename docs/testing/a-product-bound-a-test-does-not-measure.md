# A product bound a test does not measure

A remote can accept a request and never answer, so product code bounds issuer IO.
`packages/envoy/internal/oidc` bounds each discovery attempt by `discoveryAttemptTimeout` (10 s), each code exchange, refresh request and revocation by `TokenTimeout` (10 s), and each key-set read by `Keys.FetchTimeout` (10 s by default).
The listener bounds its identity check by `identityBudget` (4 s), so an unavailable issuer produces a 503 before the server's write deadline.
`packages/envoy/internal/ciphertoken` bounds each introspection of a broker token by `introspectTimeout` (5 s), so a broker that cannot be reached produces a 503 `BROKER_UNAVAILABLE`.
A test that measures an issuer's or a broker's answer, not these bounds, must not mistake a slow local issuer or stub broker for an outage.

- Give `oidc.WithWaitArm(testwait.BoundArm(t))` to `NewCodeFlow`, `NewCodeFlowOn`, `NewLazyVerifier`, `NewVerifierSet`, `NewKeys`, `NewIssuerSet` and `CheckClient` when they read the test's own issuer.
  The arm replaces each IO bound with the test's absolute wall-clock give-up (`testwait.GiveUpAt`).
  An armed token client has no competing `Client.Timeout`; its arm stays active through response-body reads and is released on failure or body close.
  A transport that records a form or response wraps the client's inherited transport, not `http.DefaultTransport`, so it keeps that arm.

- `DiscoveredVerifier` takes the same option for the listener's outer identity budget (`LazyVerifier.WaitWithin`), but does not change separately constructed keys.
  Arm those keys with `NewKeys` too.
  Eager discovery uses `testwait.Context(t)` when the test does not measure caller-context behavior.
  A verifier that needs a fake token-expiry clock uses `NewWithKeysOn` with these armed keys; `NewOn` has no wait-arm option.

- Give `ciphertoken.Options.WaitArm` `testwait.BoundArm(t)` when the verifier asks the test's own stub broker (`ciphertokentest.StubBroker`), as `internal/dispatch/api`'s `stubBrokerTokens` does.
  An armed verifier's default client has no `Client.Timeout`; the arm holds through the read of the answer's body and is released when the introspection returns.
  `TestAnUnarmedIntrospectionEndsAtFiveSecondsBeforeALateBrokerAnswers` keeps the bound itself, with no arm.

- The token-expiry clock is not the wall clock used for IO give-up.
  A fake clock still judges token expiry, confirmation age, retry spacing, timers and backoffs.
  Where an earlier product parent also bounds IO, give that parent the shared adapter `clocktest.TimeoutsAtGiveUp(t, c)`.
  It delegates `WithTimeout` to `testwait.BoundArm` while preserving every other operation of `c`.
  The sign-in membership fixtures use it because `Membership.Confirm` otherwise ends refresh at its own 15 s bound before the armed flow can read the answer.

- A test that publishes the events a process consumes, as the listener publishes them, does not measure the bus's publish bound either.
  `bus.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real()))` and `bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, clock.Real()))` hold each publish's bound (`publishBound`, 5 s on the wall clock) to the give-up: `Publish` and a core publish arm it on the client's clock, and a stored publish on the acknowledgement clock.
  `cmd/dispatch`'s `connectEventPublisher` and `cmd/listener`'s `eventPublisherBounds`, which its `connectPublisher` takes, give a client these options; the client of the process under test never takes them, since its bounds are what its tests measure.
  A raw nats.go JetStream publish takes `natsgo.Context(testwait.Context(t))`, or its JetStream context `testnats.MaxWait(t)`, in place of the 5 s or 10 s wait it would otherwise have.

- An earlier parent cancellation or deadline still wins.
  Under `-timeout 0`, the arm adds no deadline; the supplied context can still end the call.
  An unset or nil arm leaves production bounds unchanged.

- A test of a bound itself passes no arm and moves a fake clock where the product uses one.
  Keep the unarmed refresh-body tests and the listener's silent-issuer and silent-key-set tests: they check that these production limits remain effective.
