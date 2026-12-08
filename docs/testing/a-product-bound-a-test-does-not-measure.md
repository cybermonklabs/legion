# A product bound a test does not measure

Some product code bounds a call to a remote by a fixed span, for a remote that accepts the call and never answers.
A sign-in code flow or a lazy verifier (`packages/envoy/internal/oidc`) gives up a read of its issuer's discovery document after 10 s (`discoveryAttemptTimeout`), a code exchange, a refresh or a revocation after 10 s (`TokenTimeout`), and a read of the key set after 10 s (`Keys.FetchTimeout`); the listener answers an identity token 503 once its check has waited 4 s (`identityBudget`, `cmd/listener/apiauth.go`).
A test whose own issuer (`oidctest`) answers in the machine's time does not measure that bound, and on a loaded machine its call can take longer: the row then fails on the bound, not on what it tests.
`TestTheCodeFlowSignsInTheDefaultPersonUntilAnotherIsQueued` (`cmd/dev-oidc-issuer`), `TestCheckClientSpendsNoCodeOfItsOwnIssuer` and `TestCodeFlowRefreshClassifiesItsFailure` (`internal/oidc`), and `TestAListedGoogleIdentityIsAdmitted` (`cmd/listener`) failed at those bounds while their issuer answered 12 s late.

- Such a test hands the product an arm in place of its bounds: `oidc.WithWaitArm(testwait.BoundArm(t))`, which `oidc.NewCodeFlow`, `NewCodeFlowOn`, `NewLazyVerifier`, `NewKeys`, `DiscoveredVerifier` and `CheckClient` take.
  A lazy verifier's arm also bounds the listener's identity check of its tokens (`LazyVerifier.WaitWithin`).

- `testwait.BoundArm` ends each call where the test's waits give up (`testwait.GiveUpAt`), as `testwait.Context` does, whatever bound the product hands it: no wait of `testwait` for a fact takes a bound from its caller but the two `legacy.go` keeps for the callers not yet moved off them, `WithinPolling` and `Holds`.
  Under `-timeout 0` the call has no end but its own context's.

- The arm stands beside `clock.Deadline`, the end a test hands a product's bound elsewhere, because a `Deadline` counts its span from the product's clock's `Now`, which is not the wall clock's on the fake clocks the code flow, the listener's auth check and `cistore`'s `stampsOn` read the time from.

- A client of the test's own that waits on an armed product ends where the same waits do: a Dispatch listener client (`internal/dispatch/envoy`) in front of a listener whose verifier is armed takes `WithCallDeadline(clock.DeadlineAt(testwait.GiveUpAt(t)))`.

- A test of the bound itself keeps the product's bound and passes no arm, and moves a fake clock past it where the product reads one: `TestCodeFlowRefreshKeepsTimeoutWhileReadingBody` (`internal/oidc`) and `TestAnIdentityTokenOfASilentIssuerIsAnswered503` (`cmd/listener`).
