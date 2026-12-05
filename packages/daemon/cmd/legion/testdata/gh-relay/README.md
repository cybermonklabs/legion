# gh relay fixtures

The request and diagnostic text come from the planner's gh 2.98.0 captures, copied from approved plan v7.
No capture command was rerun when these files were added.
The Authorization header is omitted; the fixture process sets it from the routed credential at runtime.
The socket path is replaced by `<socket>`.

Capture command for `gh-2.98.0-request.txt`: a Python Unix-socket listener recorded the request head while gh ran as:

```sh
env -i PATH=/usr/bin:/bin HOME=<fixture-home> GH_CONFIG_DIR=<fixture-config> GH_NO_UPDATE_NOTIFIER=1 GH_PROMPT_DISABLED=1 GH_TELEMETRY=0 /usr/local/bin/gh api repos/cybermonklabs/legion/commits/9af67972a3546025dd7c93bf6cd4329fcf3d3855
```

The config set `http_unix_socket` to the listener and hosts.yml held `oauth_token: fixture-not-a-token`.
For the EOF and 429 captures the command's arguments were `api --include repos/cybermonklabs/legion --jq .visibility`.
The listener read through the request head, then either closed the connection or sent 429 with the JSON message in the fixture.
The no-socket captures removed the socket or bound and closed it without listening.
Every diagnostic exited 1.
The 429 file preserves the measured Retry-After header; the approved relay response must not send that header.
Its volatile Content-Length is omitted, so this file is diagnostic text, not a complete wire response.

The two GitHub header files are sanitized **shape extracts**, not complete captured responses.
The plan recorded an ETag prefix but not its full value or the Last-Modified value.
The suffix `-fixture` and the Last-Modified timestamp are invented, and the files contain only the fields the plan reported.
They preserve the measured weak 200 ETag, strong 304 ETag, gzip on 200, and absence of content encoding/type on 304.
Capture command from the plan, with the credential supplied on stdin, was:

```sh
printf 'Authorization: token %s\n' "$FIXTURE_CAPTURE_TOKEN" | curl -sS -D <headers> -o <body> -H @- -H 'Accept-Encoding: gzip' -H 'X-Github-Api-Version: 2022-11-28' https://api.github.com/repos/cybermonklabs/legion/commits/9af67972a3546025dd7c93bf6cd4329fcf3d3855
```

The second call added `-H 'If-None-Match: <first-etag>'`.
No token from a real capture is stored here.

## Runnable fixture contract

`ghRelayRig` reuses ghCountRig, ghShim, legionCommand and startCaptureProxy.
The stand-in reads the captured request's headers, reads the token from the actual gh config (following hosts.yml), and sends real HTTP over the configured Unix socket.
Without a socket it can dial only the fixture's loopback capture proxy, so unchanged production reaches deliberate assertions without a real network request.
A configured missing socket is never replaced by TCP.
The stand-in emits no debug-count lines.
`ghRelayObservation` records the config and hosts link while gh runs, without recording the token.
Fixture errors start `gh-relay harness:` and are distinct from `missing intended ... behavior` assertions.
The curl stand-in reads the actual Authorization header from stdin and sends real HTTP only to that same proxy.

`relayReplies` selects a response sequence by exact host, method and request URI (query included).
The last response repeats.
`Conditional` returns 304 only when the request carries the supplied response's ETag, or its Last-Modified when no ETag exists.
The 304 deliberately changes its ETag and X-Fixture-Response header: callers must still get the stored 200 headers.
`Close` closes the connection without an HTTP answer.
`relayTake` returns methods, URIs and request headers without changing the older captureRequest contract.

The runnable cache boundaries are in [gh_relay_cache_boundary_test.go](../../gh_relay_cache_boundary_test.go): expiry, authentication, storage failures, and complete-answer and total-size bounds.
The budget boundaries are in [gh_budget_state_test.go](../../gh_budget_state_test.go), including UTC-hour rollover, late refunds, persisted-state failures and request exemptions.
These tests use injected clocks and small configured bounds rather than waiting for expiry or pinning the default budget.
