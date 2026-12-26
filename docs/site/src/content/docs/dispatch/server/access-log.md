---
title: Access log
---
## Access log

Dispatch writes one INFO access-log line when a covered request ends, with no setting to turn it off:

```
time=2026-10-25T05:55:15.446Z level=INFO msg="dispatch: request" method=POST route=/api/v1/issues path=/api/v1/issues caller_kind=session caller=session-0123456789abcdef host=a.example.test address=203.0.113.9 peer=192.0.2.1 user_agent=dispatch-cli/1.0 status=201 elapsed_ms=10 bytes=412 db_ms=6 db_calls=4 db_wait_ms=0 roster_wait_ms=0 github_calls=0 credential=shared-token
```

Dispatch writes each line synchronously to its standard error as the request ends, so a log pipe that stops reading stalls every request.
A `307` redirect that Go's request router answers itself, for a path that is not clean or that lacks its trailing slash, writes no line, since no route runs.
The priorities production check (`packages/dispatch/e2e/acceptance/priorities-production.sh`) reads `user_agent`, `status`, `elapsed_ms` and `bytes` as adjacent fields, so no field may go between them.
`user_agent` and `address` together tell apart callers that share one credential, such as the shared agent token.
`github_calls` counts each hop of a redirect that a GitHub client follows, since Go's HTTP client sends each hop through the counting transport (`accesslog.GitHubTransport`).

A request whose handler panicked before it wrote a status reads `500` with `aborted=true`, though the client gets no status: net/http closes the connection (HTTP/1) or resets the stream (HTTP/2).
A `499` says the client closed the request before its answer: a page that navigated away, a page or proxy that timed out, or a client that left during a write and so does not know whether it committed.
A client that closed only its own side of the connection still reads the status the handler wrote.
Compare `elapsed_ms` with the web app's request deadline, `REQUEST_DEADLINE_MS` (30 s), to tell a slow request from a caller that gave up.

To trace a result read that used a token from the secrets broker, join its access line to the `dispatch: broker-backed GitHub token used` and `dispatch: broker-backed GitHub comparison answered` lines by `log_id`.
Join the token-use line's `grant_id` to `grant` on the broker's `broker: released a grant` line, and that line's `request` to `request_id` on the broker's `broker: grant log` decision line.
The comparison line names the repository and the compared `base` and `head`, not the authorization header or the response body.

Each line's `db_ms` is charged to its caller (a person, a session, a token by its own id, else the line's address) and counted by caller kind in `envoy_dispatch_caller_database_seconds_total`, and at each UTC minute boundary the process logs `dispatch: caller share` for each caller that held more than a tenth of that process's database time in the minute that ended.

## Handler error lines

The handler, caller-lookup and restricted-member lines never contain the error's message, which can quote private document text even after formatting loses the identifying error chain.
Use a handler error line's route and time to narrow the nearby access-log lines and their callers, paths, statuses and durations; these fields do not uniquely identify overlapping requests on the same route.
