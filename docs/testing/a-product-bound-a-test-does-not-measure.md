# A product bound a test does not measure

A remote can accept a request and never answer, so product code bounds issuer IO.
`packages/envoy/internal/oidc` bounds each discovery attempt by `discoveryAttemptTimeout` (10 s), each code exchange, refresh request and revocation by `TokenTimeout` (10 s), and each key-set read by `Keys.FetchTimeout` (10 s by default).
The listener bounds its identity check by `identityBudget` (4 s), so an unavailable issuer produces a 503 before the server's write deadline.
A test that measures an issuer's answer, not these bounds, must not mistake a slow local issuer for an outage.

- Give `oidc.WithWaitArm(testwait.BoundArm(t))` to `NewCodeFlow`, `NewCodeFlowOn`, `NewLazyVerifier`, `NewKeys`, `NewKeysAt`, `NewIssuerSet` and `CheckClient` when they read the test's own issuer.
  The arm replaces each IO bound with the test's absolute wall-clock give-up (`testwait.GiveUpAt`).
  An armed token client has no competing `Client.Timeout`; its arm stays active through response-body reads and is released on failure or body close.
  A transport that records a form or response wraps the client's inherited transport, not `http.DefaultTransport`, so it keeps that arm.

- `DiscoveredVerifier` takes the same option for the listener's outer identity budget (`LazyVerifier.WaitWithin`), but does not change separately constructed keys.
  Arm those keys with `NewKeys` too.
  Eager discovery uses `testwait.Context(t)` when the test does not measure caller-context behavior.
  A verifier that needs a fake token-expiry clock uses `NewWithKeysOn` with these armed keys; `NewOn` has no wait-arm option.
  `New` has no wait-arm option either: build with `NewKeys` and `NewWithKeys`.
  The `NewIAPVerifier` constructors inherit their key source's arm from `NewKeysAt`.

- The broker's Kubernetes identity provider reads its clusters' issuers itself, through an `oidc.NewIssuerSet` of its own, and never reads through the key source its boot hands it.
  Give the test's arm to `kubernetes.Config.WaitArm` where a test builds the provider with `kubernetes.New`, and to `boot.Settings.WithWaitArm` on the settings `boot.Load` answered where it builds the provider through `boot.Open`.
  The arm then reaches each discovery attempt, key-set read and `IssuerSet.Boot` try of those issuers.
  `ciphertest.NewRig`, `ClusterCallers` and `ClusterPods` arm the registries they build at the test's give-up.
  `ciphertest.WithKeysWaitArm` affects only the registry `NewOAuthProvider` builds itself and its exchange's keys deadline.
  Passing nil leaves those bounds unarmed; it does not change an injected registry, including `NewRig`'s, or the arms of `ClusterCallers` and `ClusterPods`.
  Production leaves `kubernetes.Config.WaitArm` unset and never calls `boot.Settings.WithWaitArm`.

- The token-expiry clock is not the wall clock used for IO give-up.
  A fake clock still judges token expiry, confirmation age, retry spacing, timers and backoffs.
  Where an earlier product parent also bounds IO, give that parent the shared adapter `clocktest.TimeoutsAtGiveUp(t, c)`.
  It delegates `WithTimeout` to `testwait.BoundArm` while preserving every other operation of `c`.
  The sign-in membership fixtures use it because `Membership.Confirm` otherwise ends refresh at its own 15 s bound before the armed flow can read the answer.
  Broker fixtures that do not measure those IO bounds give it to the API server as `api.Deps.Clock` too.
  There it replaces every `WithTimeout` on that clock, not only the route bounds: the member-kind read of the machine-login routes Dispatch relays (`projectaccess.RelayedReadBound`) and, where a fixture registers the edge, the edge's health ping (`api.Edge.PingTimeout`) as well.
  They also set `api.Deps.KeysWaitArm` and `oauth.ExchangeConfig.KeysWaitArm` to the test's arm, so identity and exchange keys deadlines cannot end the read first.
  The Dispatch-to-broker contract fixture also arms its incoming requests and its broker client's calls at the same give-up, preserving each parent context and keeping the call armed through response-body reads.
  Production leaves both arm fields unset and keeps the broker client's own timeout.

- An earlier parent cancellation or deadline still wins.
  Under `-timeout 0`, the arm adds no deadline; the supplied context can still end the call.
  An unset or nil arm leaves production bounds unchanged.

- A test of a bound itself leaves that bound unarmed and moves a fake clock where the product uses one.
  Keep the unarmed refresh-body tests and the listener's silent-issuer and silent-key-set tests: they check that these production limits remain effective.
  Broker tests of identity or exchange keys deadlines, route bounds, the member-kind read or the edge health ping keep the arms of the bounds they measure unset and keep the original clocks.
  An unrelated issuer read can still be armed: OAuth's bounded-read tests clear `Exchange.KeysWaitArm`, and use unarmed direct keys where they measure the key read, while their unmeasured cluster issuer reads remain armed.
  The held-read fixtures likewise keep their original server clock while arming unmeasured key reads.
  A broker test of the default server clock, a server registered without a clock as `cmd/cipherd` registers it, keeps `api.Deps.Clock` nil.

- A test that runs the real `cipherd` binary cannot set these Go-only arms through its environment.
  An in-process test that calls `config.Load` and `boot.Open` itself can arm the returned settings with `Settings.WithWaitArm`.
  Keep the distinction even when that test lives in `cmd/cipherd`.

- A site is no fix when no bounded issuer read runs, when boot reads an issuer but no assertion depends on the read's answer, or when the asserted result is the same at any issuer speed.
  Such a site takes no slow-issuer control.
  It may still be armed to keep one fixture form; that wiring is not evidence of a fix.
