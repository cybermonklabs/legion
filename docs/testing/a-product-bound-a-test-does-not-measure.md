# A product bound a test does not measure

A remote can accept a request and never answer, so product code bounds issuer IO.
`packages/envoy/internal/oidc` bounds each discovery attempt by `discoveryAttemptTimeout` (10 s), each code exchange, refresh request and revocation by `TokenTimeout` (10 s), and each key-set read by `Keys.FetchTimeout` (10 s by default).
The listener bounds its identity check by `identityBudget` (4 s), so an unavailable issuer produces a 503 before the server's write deadline.
A test that measures an issuer's answer, not these bounds, must not mistake a slow local issuer for an outage.

- Give `oidc.WithWaitArm(testwait.BoundArm(t))` to `NewCodeFlow`, `NewCodeFlowOn`, `NewLazyVerifier`, `NewKeys`, `NewKeysAt`, `NewIssuerSet` and `CheckClient` when they read the test's own issuer.
  The arm replaces each IO bound with the test's absolute wall-clock give-up (`testwait.GiveUpAt`).
  Build an armed client on `oidc.NewArmedTransport`, whose doc says how long the arm holds.
  A transport that records a form or response wraps that armed transport, so it keeps the arm.

- `DiscoveredVerifier` takes the same option for the listener's outer identity budget (`LazyVerifier.WaitWithin`), but does not change separately constructed keys.
  Arm those keys with `NewKeys` too.
  Eager discovery uses `testwait.Context(t)` when the test does not measure caller-context behavior.
  A verifier that needs a fake token-expiry clock uses `NewWithKeysOn` with these armed keys; `NewOn` has no wait-arm option.
  `New` has no wait-arm option either: build with `NewKeys` and `NewWithKeys`.
  The `NewIAPVerifier` constructors inherit their key source's arm from `NewKeysAt`.

- The broker's Kubernetes identity provider reads its clusters' issuers itself, through an `oidc.NewIssuerSet` of its own, and never reads through the key source its boot hands it.
  Give the test's arm to `kubernetes.Config.WaitArm` where a test builds the provider with `kubernetes.New`, and to `boot.Settings.WithWaitArm` on the settings `boot.Load` answered where it builds the provider through `boot.Open`.
  The arm then reaches each discovery attempt, key-set read and `IssuerSet.Boot` try of those issuers.
  `ciphertest.NewRig`'s doc names each bound it moves to the test's give-up.

- The token-expiry clock is not the wall clock used for IO give-up.
  A fake clock still judges token expiry, confirmation age, retry spacing, timers and backoffs.
  Where an earlier product parent also bounds IO, give that parent the shared adapter `clocktest.TimeoutsAtGiveUp(t, c)`.
  It delegates `WithTimeout` to `testwait.BoundArm` while preserving every other operation of `c`.
  The sign-in membership fixtures use it because `Membership.Confirm` otherwise ends refresh at its own 15 s bound before the armed flow can read the answer.
  A broker test that does not measure those IO bounds gives it to the API server as `api.Deps.Clock` too, which replaces every `WithTimeout` on that clock, not only the route bounds.
  The identity keys deadline is the request's deadline less a reserve, so it follows the armed route bound.
  The exchange's keys deadline is 3 s on the wall clock, which an armed request deadline does not extend, so such a test also sets `oauth.ExchangeConfig.KeysWaitArm` to the test's arm.

- An earlier parent cancellation or deadline still wins.
  Under `-timeout 0`, the arm adds no deadline; the supplied context can still end the call.
  An unset or nil arm leaves production bounds unchanged.

- A test of a bound itself leaves that bound unarmed and moves a fake clock where the product uses one.
  Keep the unarmed refresh-body tests and the listener's silent-issuer and silent-key-set tests: they check that these production limits remain effective.
  A broker test of a route bound, the identity or exchange keys deadline, the member-kind read or the edge health ping keeps the server clock it measures unwrapped and the arm of the bound it measures unset.
  An issuer read the test does not measure can stay armed beside it.

- A test that runs the real `cipherd` binary cannot set these Go-only arms through its environment.
  An in-process test that calls `config.Load` and `boot.Open` itself can arm the returned settings with `Settings.WithWaitArm`.
  Keep the distinction even when that test lives in `cmd/cipherd`.
