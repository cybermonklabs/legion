---
title: Access log
parent: dispatch-server
depends_on: [contracts, dispatch-auth]
paths: [packages/envoy/internal/dispatch/accesslog]
---
Dispatch's one line per served request. `Handler` and `HandlerFunc`, and their `On` forms that take a clock, wrap a route. `api` wraps each route it registers and its two sockets. `internal/dispatch/routes` wraps the routes it mounts beside the API's, but not the dashboard's files: `staticHandler` serves those files and writes no line for them. When the request ends, the line names the method, the route pattern, the caller that the authentication layer resolved and the credential behind it, the Host, the address and user agent the request came from, the status, the time it took and the bytes of body it wrote. It also says how much of that time went to the database, to waits for a pooled connection and to reads of the listener's session list (`Timing`). A request refused before any route read it writes the same line (`Refused`). The line never carries a token, a cookie, a query string or a body: a search's line carries a keyed hash of the search in its place (`NoteSearch`), and each text a caller wrote is clipped (`Clip`).

Other server packages add to the line of the request they serve. `api`, `docs` and `internal/dispatch/routes` record on the line the caller that they resolve (`Note`). `api` and `githubapi`'s proxy mark a client that closed the connection (`ClosedByClient`). `searchorigin` names a search's caller as the line names it (`Caller`). `store`'s pool tracer adds each statement's database time, and each wait for a pooled connection, to the `Timing` of the request whose context ran it (`TimingOf`), which is why `dispatch-store` depends on this component.

The edge to `contracts` is the line's: it reads the web build's header and query parameter, the timing headers, and the upload and message sources it names, from `internal/contracts`. The edge to `dispatch-auth` is the address a trusted proxy forwarded (`auth.ForwardedAddress`). Its clock is `internal/clock`, which `envoy` holds. `accesslogtest` is test code: only tests import it.
