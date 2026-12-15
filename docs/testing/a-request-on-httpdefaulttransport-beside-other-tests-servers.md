# A request on `http.DefaultTransport` beside other tests' servers

`httptest.Server.Close` also closes the idle connections of `http.DefaultTransport`, when that transport has a `CloseIdleConnections` method (`net/http/httptest`'s `Server.Close`).
An answer with no body puts its connection back in the idle pool before the request returns, so a close of the idle connections in that gap breaks the request with `net/http: HTTP/1.x transport connection broken: http: CloseIdleConnections called`.
`cmd/legion`'s tests run legion's commands in their own process, in parallel beside many test servers, and some of those commands send on `http.DefaultTransport`.
So the package's `TestMain` puts the default transport under `sharedTransport`, a type whose one method is `RoundTrip`, and no server's `Close` reaches those requests; `TestAnotherServersCloseLeavesTheDefaultTransportsConnectionOpen` fails without it.
A run of the test binary as `legion` (`testMainEnv`) keeps the default as it is.
`sharedTransport` is no `*http.Transport`, so code in that process that reads `http.DefaultTransport` as one after `TestMain` panics; a package variable's initializer, such as `internal/workspace`'s `bucketClient`, runs before `TestMain` and is safe.
`internal/cipher/oauth`'s `TestMain` puts the default transport under a `sharedTransport` of its own, with a `TestAnotherServersCloseLeavesTheDefaultTransportsConnectionOpen` of its own, because there product code (the issuers' discovery and key reads, a project-access client made with none) sends on it beside the tests' own requests.
Another package's test that sends on `http.DefaultTransport` beside other tests' servers meets the same failure: give that client a transport of its own.

Closing a test server can refuse a new connection or reset one the server already accepted, even with a transport of its own.
`TestARetriedTradeIsLoggedAsWhatHappened` keeps the listener open and uses `http.ErrAbortHandler` after it reads each renewal request, so the trade reaches the server without receiving an HTTP response.

`packages/envoy/cmd/cipherd`'s tests share one process-owned clone of the concrete default transport and one client on it.
`TestMain` closes the clone's idle connections after `cmdtest.Main` returns, before exiting.
The default itself stays unchanged and concrete because production client setup reads it as a `*http.Transport`.
The plain broker client, DPoP wrapper, pod clients and front proxy all use that owned pool.
Requests to a broker use the shared wait bound (`testwait.Context(t)`, or `testwait.GiveUpAt(t)` with per-call cancellation inside polling helpers) through header waits and body reads, unless they already have a stricter explicit bound.

`ciphertest.NewBrowser` clones the supplied transport once when it is a concrete `*http.Transport`, including the TLS configuration of an `httptest` server's client.
It closes that clone's idle connections when the constructor's test ends.
Other supplied `RoundTripper` implementations remain caller-owned, so their routing and wrapping stay intact.
Each `Browser.Get` or `Browser.Post` uses its caller's `testwait.Context(t)`, rather than retaining the constructor's context.
