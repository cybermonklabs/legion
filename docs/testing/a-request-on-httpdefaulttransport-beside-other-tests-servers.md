# A request on `http.DefaultTransport` beside other tests' servers

`httptest.Server.Close` also closes the idle connections of `http.DefaultTransport`, when that transport has a `CloseIdleConnections` method (`net/http/httptest`'s `Server.Close`).
A request that is about to reuse one of those connections at that instant fails with `net/http: HTTP/1.x transport connection broken: http: CloseIdleConnections called`.
`cmd/legion`'s tests run legion's commands in their own process, in parallel beside many test servers, and some of those commands send on `http.DefaultTransport`.
So the package's `TestMain` puts the default transport under `sharedTransport`, a type whose one method is `RoundTrip`, and no server's `Close` reaches those requests; `TestAnotherServersCloseLeavesTheDefaultTransportsConnectionOpen` fails without it.
A run of the test binary as `legion` (`testMainEnv`) keeps the default as it is.
`sharedTransport` is no `*http.Transport`, so code in that process that reads `http.DefaultTransport` as one after `TestMain` panics; a package variable's initializer, such as `internal/workspace`'s `bucketClient`, runs before `TestMain` and is safe.
Another package's test that sends on `http.DefaultTransport` beside other tests' servers meets the same failure: give that client a transport of its own.
