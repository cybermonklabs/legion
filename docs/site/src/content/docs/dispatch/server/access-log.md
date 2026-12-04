---
title: Access log
---
## Access log

Dispatch writes one line per served request, always, with no setting to turn it off.
It is written at INFO when the request ends, through the process's own logger:

```
time=2026-10-25T05:55:15.446Z level=INFO msg="dispatch: request" method=POST route=/api/v1/issues path=/api/v1/issues caller_kind=session caller=session-0123456789abcdef host=a.example.test address=203.0.113.9 peer=192.0.2.1 user_agent=dispatch-cli/1.0 status=201 elapsed_ms=10 bytes=412 db_ms=6 db_calls=4 db_wait_ms=0 roster_wait_ms=0 credential=shared-token
```

Each item below names a field of the line, then what it holds.

- `method`

  The request's HTTP method.

- `route`

  The route's own pattern (`/api/v1/issues/{key}`), so one route's requests group together whatever ids their paths carry;
  `unmatched` for a path under `/api`, `/v1`, `/auth`, `/ws` or `/healthz` that no route answers.
  `/auth/start` and `/auth/callback` answer a former address's host with the `404` of a path no route serves, and log that request under their own pattern, once.
  `refused` is the route of a request that the router refuses before any route reads it: the `400 FORWARDED_FOR_INVALID` of a request from a peer in `DISPATCH_TRUSTED_PROXY_RANGES` whose `X-Forwarded-For` that proxy could not have written (`accesslog.Refused`).
  Its line holds the same fields as every other line, its `caller_kind` is `anonymous`, and its `address` is the connection's own address.

- `path`

  The request path as it was sent, still escaped (`a%2Fb` stays `a%2Fb`), without its query string.

- `caller_kind`

  How the caller authenticated: `user` (a signed-in person), `session` (the session a bearer named in its `actor`, or the one a broker-issued token proved), `token` (a personal agent token with no session named), `service` (a verified service-account token), `broker-token` (an access token the secrets broker issued, on a line no session was named on), `shared-token` (`DISPATCH_AGENT_TOKEN` with no session named), or `anonymous` (a public route, a request whose credential was refused, an `unmatched` path, or a `refused` request).

- `caller`

  Who that is: the person's lowercase email, the session id, the personal token's owner, the service-account subject, or the person a broker-issued token acts for.
  `shared-token` and `anonymous` name nobody.

- `host`

  The `Host` the request was sent to, as the client wrote it, with its case and its port.
  It says which of the server's addresses the caller uses: `DISPATCH_SERVER_URL`, a served address or a former address.
  So an operator moves an address to `DISPATCH_FORMER_ORIGINS`, and later removes it, only when no caller that matters still uses it.
  A forwarded header changes nothing here.
  The line of a Google sign-in callback names the person (`caller`) and the address the sign-in came back to (`host`).

- `address`

  The caller's address, `auth.ForwardedAddress`, which one middleware around the router reads once for each request under `DISPATCH_TRUSTED_PROXY_RANGES`.
  On a connection from a peer in a listed range, it is the second entry from the right of the one `X-Forwarded-For` line, the client address that a proxy such as Google's internal Application Load Balancer appends before the address of its forwarding rule, and for an IPv6 client the /64 that holds it.
  An entry to the left of that one is text the caller wrote, and the line never names it.
  A request from such a peer whose header that proxy could not have written is answered `400 FORWARDED_FOR_INVALID`, and its line names the connection's own address, under the route `refused`.
  On any other connection it is the rightmost `X-Forwarded-For` entry, the address the load balancer in front of Dispatch saw, or the connection's own address when there is none.

- `peer`

  The connection's own address without its port: the hop that reached Dispatch.
  Unlike `address`, a caller cannot forge it, so a caller that reaches Dispatch directly is still named.

- `user_agent`

  The request's `User-Agent`.
  With `address`, it tells apart callers that share one credential.

- `status`

  The response status.
  A handler that panicked before writing is logged as `500`; the client gets a closed connection, not a status.
  A request that its client closed before the answer (a page that navigated away, a search the bar replaced) and that failed for that reason is logged as `499`, nginx's status for it, and no `ERROR` line calls it a server fault; it is still answered the error it met, which reaches the client only where the client half-closed and still reads.
  A client that gave up waiting closes the same way, so a `499` also covers a request the web page abandoned at its 30-second deadline, one a proxy timed out, and one whose commit the close interrupted with its outcome unknown: its `elapsed_ms` tells a slow request (about `30000` for the page) from a page that moved on.
  A cancel that Dispatch made itself (a handler's own deadline or context) is still a `500` with its `msg="dispatch: API handler failed"` line.
  A keyed write (`Idempotency-Key`, Keyed writes above) runs to its end whatever its client does, so its line keeps the status the write answered.

- `elapsed_ms`

  How long the request took, in milliseconds.
  A websocket's line is written when its connection ends, so it carries the connection's whole life.

- `bytes`

  The response body the handler wrote.
  A websocket upgrade is `101` with `0` bytes: its frames are written on the connection it took.

- `db_ms`

  The milliseconds the request spent in database statements made on its own context: each statement from its send to its end, as the store's pgx tracer sees it (`store.requestTimer`).
  A query ends when its rows close, so the time the handler spends reading and scanning its rows is inside its time; a batch runs from its send to the close of its results.
  Statements the request runs side by side each add their own time, so `db_ms` can pass `elapsed_ms`.
  Work Dispatch runs on a context of its own adds nothing: the listener fetch behind `roster_wait_ms` and its write of the stored copy, the work a request hands to the background (a broadcast's delivery, a question's answering run and the store of display trees, each on a context that masks the request's line, `api.detachedFrom`), and a websocket's heartbeat checks of its caller.

- `db_calls`

  How many statements those were: each statement sent on its own (a transaction's `begin` and `commit` among them), each query of a batch, and each copy.
  When pgx prepares a statement before it runs it, the prepare is inside that statement's time and is not counted on its own.

- `db_wait_ms`

  The milliseconds the request waited for a pooled connection: from the start of each acquire to the connection the pool handed over, which takes in the time to open a connection when the pool opens one for it.
  It is not part of `db_ms`.

- `roster_wait_ms`

  The milliseconds the request spent reading the listener's session list for a `route_status` or an agents list (`readRouteRoster`): its read of the stored copy every process shares, and any wait for a fetch from the listener when that copy is older than 5 s.
  `0` when the request read no roster, as a list with no routed issue does.
  The read of the stored copy is a statement, so its time is in `db_ms` and `db_calls` too.

- `credential`

  Only on a `session` line: the credential behind the session.
  `token:<owner>`, `service:<subject>`, `shared-token`, or, for a broker-issued token, `broker-token:<person>`, which is `broker-token:service:<service>` for a token that names no person (a machine's, or a job's, whose service is the identity its job entry lists).
  For every one but a broker-issued token's, that session id is the caller's own text; under a broker-issued token the credential itself named it.

- `search_key`

  Only on a search's line (`GET /api/v1/search`, `GET /api/v1/search/results` and `GET /api/v2/search-results`): 16 hex characters, the first 64 bits of an HMAC-SHA256 of the normalized request.
  The request is one JSON array of `q` after trimming, `project` (a `/api/v2` search that names one `project` included), the projects of a `/api/v2` search that names two or more, `number_project`, `status`, `author`, `updated_since` or a `/api/v2` search's `from` (RFC 3339 in UTC with nanoseconds, or empty), a `/api/v2` search's `to` (the same, or empty), `kind` (the normalized kind set), `limit`, `offset`, `keywords_only`, whether the caller reads display trees, and `as_of`, the cut a search at a past time reads, by its `as_of` or by a token that carries one (RFC 3339 in UTC with nanoseconds, or empty for a search of the present); the caller is not in it.
  So a search at a past time and the same search of the present carry two keys, as do the same search at two cuts, while one cut spelled in two time zones carries one.
  One search sent again carries one key, and two searches that differ in any of those carry two, so the log counts repeats of a search without holding its text.
  The key of the HMAC is 32 random bytes the server makes when it starts and never writes out, so no setting names it, two processes key the same search differently, and nobody who reads the log can hash a guessed query to match it.

- `search_shape`

  Only on a search's line: the statement the search chose, named before it ran, so a search answered `503 SEARCH_TIMEOUT` or closed by its client names it too.
  `keyword` (`keywords_only`), `keyword-degraded` (keywords because no embedder answered), `meaning-every` (meaning search of every project), `meaning-scoped` (of one project, once the embeddings' project fill is done) or `meaning-joined` (a search narrowed by `status`, `author` or `updated_since`, or of one project before that fill is done), each followed by `+broadened` when a query that matched nothing ran a second time over its rarest words; `none` for a query of stop words alone, which runs no statement; `busy` for a meaning search answered `503 SEARCH_BUSY` because the process's four meaning slots were all held, which calls no embedder and runs no statement.
  A search at a past time (`as_of`) names `keyword` or `keyword-degraded` for the keyword statement at its cut, and `meaning-as-of` for the one meaning statement it runs at its cut, and is never broadened.

- `search_fallback`

  `keyword` when a canceled meaning statement caused a bounded keyword read, whose answer the search then gave: its hits, marked `degraded: "meaning_timeout"`, on a `200`, or `503 SEARCH_TIMEOUT` where it failed or found nothing.
  With `DISPATCH_SEARCH_HEDGE_AFTER` set, a search whose meaning statement runs past the hedge names `keyword` the same way once its meaning statement has run out, and `keyword-cancelled` where, after the hedge started the keyword read, the meaning statement answered or failed otherwise than at its bound, and the search discarded the read, cancelling it if it still ran: on a `200` that is a full answer.
  So a `200` naming `keyword` is a marked answer, whichever way the keyword read was started, and a line naming neither ran no keyword read beside or after its meaning statement.
  `search_shape` keeps the original meaning statement's shape, even when the fallback returns hits.

- `cut`

  Only on the line of a request served at a past time.
  `as_of` when the query's `as_of` set the cut, or `token` when the cut came from the caller's read-only token, even if the request also sent `as_of`.
  No `cut` appears on a request served at the present, including a cut token's read of `GET /api/v1/whoami` or `GET /api/v2/me`, or on a request refused before it was served at the cut.
  The field carries no time of the cut.

- `web_build`

  Only on a dashboard page's line: the build the page names, its entry chunk (`/assets/index-*.js`) or, under Vite's dev server, its build id.
  A request carries it in `Dispatch-Web-Build` (`contracts.DispatchWebBuildHeader`), on every read, write, upload and builds check the page makes; the live socket's upgrade carries it as the query parameter `web_build` (`contracts.LiveSocketWebBuildParam`), since a browser sets no header on a websocket, and the header wins where a request carries both.
  The line reads that parameter on the live socket's line alone, and parses no other route's query for it.
  It grants nothing: authentication and permission never read it.
  A line with none is an agent's, a CLI's, or a page loaded from a build before pages named theirs.

- `aborted`

  Only when the handler panicked (an artifact download whose store fails mid-stream aborts this way): `true`.
  The line is still written, and the panic still reaches the server.

The four fields after `bytes` are on every line, `0` when the request spent nothing there, and they come right after it: a production look (`packages/dispatch/e2e/acceptance/priorities-production.sh`) reads `status`, `elapsed_ms` and `bytes` as fields next to each other, so no field goes between them.
The line never carries a token, a cookie, a query string, a request body or a response body; a search's line carries `search_key` in place of its query, and a live socket's line carries `web_build` from the one query parameter that names it.
The text in it a caller wrote, `method`, `path`, a session's `caller`, `host`, `address`, `user_agent` and `web_build`, is each cut to 256 bytes.

A websocket resolves its caller again on every heartbeat, and that resolution does not change the line: it names the caller the connection was admitted as.

Every route the server answers writes one:
every `/api/v1` route, the document websocket and the live socket (`/ws/live`), `/auth/*`, the GitHub proxy `/api/github/rest/`, and the 404 an `unmatched` path gets (a known path called with a method its route does not serve is one too).
The dashboard's own pages and assets write none, so a browser's page loads do not bury the callers.
`/healthz`, which a load balancer calls every few seconds, `/livez`, which a liveness or startup probe calls, and `/metrics`, which a scraper calls, write none either.
Three answers are given before any route runs and write none:
the `403` a cookie request from another origin gets (a cookie write at a former address included), the `421` a request for another host gets on a server with local sign-in, and the `307` redirect Go's router gives an unclean path (`/api/v1//issues`) or a prefix route called without its trailing slash (`/api/github/rest`).
A fourth is given before any route runs and writes one, so the log shows who still calls `/api/v1` once it has ended:
the `410 API_V1_ENDED` a path under `/api/v1` gets once `DISPATCH_API_V1_END` has passed (see the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)), its `route` the pattern of the route that would have answered it, or `unmatched` where none would, as for the `404` of an unknown path.
Another answer, the `400 FORWARDED_FOR_INVALID` of a request from a peer in `DISPATCH_TRUSTED_PROXY_RANGES` whose `X-Forwarded-For` that proxy could not have written, is given before any route runs and writes one line, with the route `refused`.
Match the line as `msg="dispatch: request"`: the previous-shared-token warning's message starts with the same words.
The line is one synchronous write to stderr per request, so a log pipe that blocks stalls requests.

