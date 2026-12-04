---
title: Access log
---
## Access log

Dispatch logs one line per request covered below, with no setting to turn it off.
The process writes the line at INFO when the request ends:

```
time=2026-10-25T05:55:15.446Z level=INFO msg="dispatch: request" method=POST route=/api/v1/issues path=/api/v1/issues caller_kind=session caller=session-0123456789abcdef host=a.example.test address=203.0.113.9 peer=192.0.2.1 user_agent=dispatch-cli/1.0 status=201 elapsed_ms=10 bytes=412 db_ms=6 db_calls=4 db_wait_ms=0 roster_wait_ms=0 credential=shared-token
```

[`packages/envoy/internal/dispatch/accesslog/accesslog.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/accesslog/accesslog.go#L512) defines each field and explains what it means, in the order it is written.
From `packages/envoy`, run `go doc ./internal/dispatch/accesslog` for the package documentation.

The log does not include token or cookie values, request or response bodies, or raw query strings.
It does include a search fingerprint and, for the live socket, the build identifier from the query parameter that names it.

A websocket resolves its caller again on every heartbeat, and that resolution does not change the line: it names the caller the connection was admitted as.

Both versions of the Dispatch API, the document and live sockets, the sign-in routes and the GitHub REST proxy write an access-log line.
An unmatched path reserved for the API also logs its 404, including a known path called with a method that no route serves.
The dashboard's own pages and assets write none, so a browser's page loads do not bury the callers.
`/healthz`, which a load balancer calls every few seconds, `/livez`, which a liveness or startup probe calls, and `/metrics`, which a scraper calls, write none either.
Three answers are given before any route runs and write none:
the `403` a cookie request from another origin gets (a cookie write at a former address included), the `421` a request for another host gets on a server with local sign-in, and the `307` redirect Go's router gives an unclean path (`/api/v1//issues`) or a prefix route called without its trailing slash (`/api/github/rest`).
A fourth is given before any route runs and writes one, so the log shows who still calls `/api/v1` once it has ended:
the `410 API_V1_ENDED` a path under `/api/v1` gets once `DISPATCH_API_V1_END` has passed (see the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)), its `route` the pattern of the route that would have answered it, or `unmatched` where none would, as for the `404` of an unknown path.
Another answer, the `400 FORWARDED_FOR_INVALID` of a request from a peer in `DISPATCH_TRUSTED_PROXY_RANGES` whose `X-Forwarded-For` that proxy could not have written, is given before any route runs and writes one line, with the route `refused`.
Match the line as `msg="dispatch: request"`: the previous-shared-token warning's message starts with the same words.
The line is one synchronous write to stderr per request, so a log pipe that blocks stalls requests.

