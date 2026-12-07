---
title: Access log
---
## Access log

Dispatch writes one INFO access-log line when a covered request ends, with no setting to turn it off:

```
time=2026-10-25T05:55:15.446Z level=INFO msg="dispatch: request" method=POST route=/api/v1/issues path=/api/v1/issues caller_kind=session caller=session-0123456789abcdef host=a.example.test address=203.0.113.9 peer=192.0.2.1 user_agent=dispatch-cli/1.0 status=201 elapsed_ms=10 bytes=412 db_ms=6 db_calls=4 db_wait_ms=0 roster_wait_ms=0 credential=shared-token
```

The log covers API, WebSocket, sign-in and GitHub proxy requests, not dashboard page loads or routine probes.
It records the caller and request timing without logging token or cookie values, bodies or raw query strings.
See “Field names in the order write emits them” in [`accesslog.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/accesslog/accesslog.go) for the meaning of each field.
From `packages/envoy`, run `go doc ./internal/dispatch/accesslog` for the full coverage rules.

Dispatch writes one `dispatch: agent stop` Info line for each call to the live stream relay.
After the relay result and any withdrawal write attempt, Dispatch reads the listener registry and logs the result in separate work that the HTTP response does not wait for.
The listener client's call window bounds the lookup.
The line names the target session, caller kind, person, acting session, registered plugin and version, turn, outcome, and withdrawal counts (`withdrawn_recorded`, `withdrawn_skipped`).
`elapsed_ms` ends when the relay answers or the HTTP wait ends, before database writes or the registry lookup.
The line includes `cause` for a failed relay answer and reports registry and database failures with `session_plugin_error` and `record_error`.
It carries no message body.
While serving, Dispatch writes a separate `dispatch: late agent stop answer` Info line for a valid late reply received before the cutoff.
It has the same correlation fields and withdrawal counts.
Its `elapsed_ms` ends when Dispatch accepts the late answer.


