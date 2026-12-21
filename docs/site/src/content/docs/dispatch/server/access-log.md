---
title: Access log
---
## Log lines

Every log line the server and its subcommands write goes to stderr as one JSON object, in the form `logging.NewCloudHandler` writes (`internal/logging`):
`time` (RFC 3339 in UTC), `severity` (`INFO`, `WARNING` or `ERROR`, Cloud Logging's names for slog's levels; the handler writes no DEBUG line) and `message`, then each attribute as a member of its own, a number as a JSON number and a duration as its Go string (`1m30s`).
Cloud Logging reads such a line as a structured entry: its `jsonPayload` holds `message`, `time` and the attributes, and the entry's `severity` is the line's.
Text a subcommand writes for the person who runs it (its usage, a refused argument, a failure, its report) is not a log line and stays text on the stream it uses.

A build older than this form writes the same lines as slog text, `time=… level=INFO msg="…" key=value`, and the log store keeps those lines, so a read of the store, or of a deployment that can roll back to such a build, takes both forms.
In a Cloud Logging filter each term names both, and the terms are joined with `AND`, as `packages/dispatch/e2e/acceptance/lib.sh` joins them:

```bash
gcloud logging read 'resource.type="k8s_container" AND resource.labels.namespace_name="dispatch"
  AND (textPayload:"msg=\"dispatch: request\"" OR jsonPayload.message="dispatch: request")
  AND (textPayload:"route=/api/v1/whoami " OR jsonPayload.route="/api/v1/whoami")' \
  --project <project> --freshness=1h
```

## Access log

Dispatch writes one INFO access-log line when a covered request ends, with no setting to turn it off, as one JSON object (Log lines, above):

```json
{"time":"2026-10-25T05:55:15.446123456Z","severity":"INFO","message":"dispatch: request","method":"POST","route":"/api/v1/issues","path":"/api/v1/issues","caller_kind":"session","caller":"session-0123456789abcdef","host":"a.example.test","address":"203.0.113.9","peer":"192.0.2.1","user_agent":"dispatch-cli/1.0","status":201,"elapsed_ms":10,"bytes":412,"db_ms":6,"db_calls":4,"db_wait_ms":0,"roster_wait_ms":0,"github_calls":0,"credential":"shared-token"}
```

The log covers API, WebSocket, sign-in and GitHub proxy requests, not dashboard page loads or routine probes.
It records the caller and request timing without logging token or cookie values, bodies or raw query strings.
See “Field names in the order write emits them” in [`accesslog.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/accesslog/accesslog.go) for the meaning of each field.
From `packages/envoy`, run `go doc ./internal/dispatch/accesslog` for the full coverage rules.

A member of a read of several records (`GET /api/v1/reference-reads`, `GET /api/v2/reference-reads`) whose single read answers a server fault (`5xx`) writes a line of its own beside that request's line; the doc comment of `accesslog.Member` says which fields it carries and when it writes none.
A member whose single read panics ends the read of several as a panicking handler ends its request: that request's line reads `500`, marked `"aborted":true`.

The live-stream relay also writes agent-stop and late-answer diagnostic lines.
[`createAgentInterrupt`, `recordLateAgentStop` and `logAgentStop`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/agent_interrupts.go) define their timing, asynchronous registry lookup and withdrawal fields.


## Handler error lines

A server fault writes an ERROR line beside the request's access-log line: `dispatch: API handler failed`.
A `500` the handler named also records its answer's `code`.
An unreadable document writes a WARNING line: `dispatch: API document outside Proof schema` for a stored tree outside the schema, `dispatch: API document history cannot load` for unloadable history, or `dispatch: API refused a document too large to store` for an oversized write.
A schema refusal from a tree the server produced is logged at ERROR instead.
A document holding an unknown element writes a separate warning naming those elements; an unknown enum value is named by its block and attribute, not its text.

Handler error lines never contain the error's message, which can quote private document text even after formatting loses the identifying error chain.
[`docs.LoggedFault`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/logged_fault.go) owns the structured error fields: fixed refusal and sentinel classes, SQLSTATE and constraint names without row values, and Go types in outermost-first order.
[`logHandlerError` and `handlerSite`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/handler_errors.go) add the answering function and line, past forwarding helpers, and the registered route pattern rather than the request path.
Use that route and time to find the request's access-log line and its caller, path, status and duration.
Document parsing and read-back refusals also omit document text while keeping the full refusal for the caller: a read-back mismatch logs its block id and difference kind, and a parse refusal logs its class.

Ask-repair interval summaries use the same structured error group, so a document refusal and a pass deadline remain visible together without document text.
Boot tasks use that group for a recognized document refusal; other boot failures retain their existing diagnostic message.
Counts, retry decisions and caller refusals are unchanged.
