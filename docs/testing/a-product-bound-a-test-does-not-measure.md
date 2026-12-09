# A product bound a test does not measure

A remote can accept a request and never answer, so product code bounds issuer IO.
`packages/envoy/internal/oidc` bounds each discovery attempt by `discoveryAttemptTimeout` (10 s), each code exchange, refresh request and revocation by `TokenTimeout` (10 s), and each key-set read by `Keys.FetchTimeout` (10 s by default).
The listener bounds its identity check by `identityBudget` (4 s), so an unavailable issuer produces a 503 before the server's write deadline.
A test that measures an issuer's answer, not these bounds, must not mistake a slow local issuer for an outage.

- Give `oidc.WithWaitArm(testwait.BoundArm(t))` to `NewCodeFlow`, `NewCodeFlowOn`, `NewLazyVerifier`, `NewKeys`, `NewKeysAt` and `CheckClient` when they read the test's own issuer.
  The arm replaces each IO bound with the test's absolute wall-clock give-up (`testwait.GiveUpAt`).
  An armed token client has no competing `Client.Timeout`; its arm stays active through response-body reads and is released on failure or body close.
  A transport that records a form or response wraps the client's inherited transport, not `http.DefaultTransport`, so it keeps that arm.

- `DiscoveredVerifier` takes the same option for the listener's outer identity budget (`LazyVerifier.WaitWithin`), but does not change separately constructed keys.
  Arm those keys with `NewKeys` too.
  Eager discovery uses `testwait.Context(t)` when the test does not measure caller-context behavior.
  A verifier that needs a fake token-expiry clock uses `NewWithKeysOn` with these armed keys; `NewOn` has no wait-arm option.
  `New` has no wait-arm option either: build with `NewKeys` and `NewWithKeys`.
  The `NewIAPVerifier` constructors inherit their key source's arm from `NewKeysAt`.

- The token-expiry clock is not the wall clock used for IO give-up.
  A fake clock still judges token expiry, confirmation age, retry spacing, timers and backoffs.
  Where an earlier product parent also bounds IO, give that parent the shared adapter `clocktest.TimeoutsAtGiveUp(t, c)`.
  It delegates `WithTimeout` to `testwait.BoundArm` while preserving every other operation of `c`.
  The sign-in membership fixtures use it because `Membership.Confirm` otherwise ends refresh at its own 15 s bound before the armed flow can read the answer.
  Broker fixtures give it to the API server as `api.Deps.Clock` too.
  There it replaces every `WithTimeout` on that clock, not only the route bounds: the member-kind read of the machine-login routes Dispatch relays (`projectaccess.RelayedReadBound`) and, where a fixture registers the edge, the edge's health ping (`api.Edge.PingTimeout`) as well.
  They also set `api.Deps.KeysWaitArm` and `oauth.ExchangeConfig.KeysWaitArm` to the test's arm, so identity and exchange keys deadlines cannot end the read first.
  Production leaves both fields unset.

- An earlier parent cancellation or deadline still wins.
  Under `-timeout 0`, the arm adds no deadline; the supplied context can still end the call.
  An unset or nil arm leaves production bounds unchanged.

- A test of a bound itself passes no arm and moves a fake clock where the product uses one.
  Keep the unarmed refresh-body tests and the listener's silent-issuer and silent-key-set tests: they check that these production limits remain effective.
  Broker tests of identity or exchange keys deadlines, route bounds, the member-kind read or the edge health ping leave those arms unset and keep the original server clock.
  A broker test of the default wiring, a server registered without a clock as `cmd/cipherd` registers it, keeps `api.Deps.Clock` nil.
