# Session-list captures and constructed faults

These inputs exercise `GET /v1/sessions?include=unresponsive` through the daemon's listener client.
The listener's successful body is an array of `listenerwire.SessionInfo`, not an object containing an array.
A failed read must not become an empty list.

## Listener and capture configuration

The capture helper is `internal/testenvoy/probe_shape_test.go::TestCapturePinnedListenerSessionShapes`.
It uses `testenvoy.Start`, the existing NATS fixture and `testbuild.ProvisionFixtureBuckets`, rather than another listener harness.
It refuses a binary that `testenvoy.CheckPinned` cannot tie to the production listener commit with an unmodified tree.

The listener pin is `legion-envoy-v38.2.0`, commit `9e78cb990a2efe948a5a6f99921e11fcb0d1f243`, image `ghcr.io/cybermonklabs/legion/envoy@sha256:9a2dee9ec12cc4d11750dcdffec3961edad8520df2e5f26a1476fc8637c0e342`.
The production grants pin is `envoy-infra-v10.181.0`, commit `8ab38252238f5c627bc406cd5e0a08d33d7ad2be`.
The capture's NATS fixture is an isolated test server, not production's bus.
`packages/daemon/internal/daemon/RIG.md`, "The pins and how they move", gives the joint read of the image, grants and production session age.

Only this capture shortens the listener's windows:

| Setting | Capture value |
| --- | --- |
| `ENVOY_SESSION_LIVE_WINDOW` | `5s` |
| `ENVOY_SESSION_GONE_HORIZON` | `20s` |
| `ENVOY_SESSION_MAX_AGE` | `3m` |

The bucket age outlasts the gone horizon, so the gone capture cannot be explained by the bucket expiring the registration first.
It cannot be shorter than the session bucket's two-minute duplicate window, which the listener refuses to undercut at its start.
These settings change no production threshold or live-proof rig default.

## Capture command

Use an already built pinned listener and the existing isolated NATS fixture.
Both `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL` must be set for a run without Docker.
The server must satisfy `internal/testnats`'s version requirement, currently nats-server 2.15.3 or later.
If `LEGION_E2E_PREBUILT_ENVOY` is set, its directory must contain `fixturebuckets`, as `testbuild.ProvisionFixtureBuckets` requires.

From the repository root:

```sh
: "${TMPDIR:?}" "${LEGION_TEST_NATS_URL:?}" "${LEGION_TEST_NATS_MONITOR_URL:?}" "${LEGION_E2E_ENVOY_LISTENER:?}"
export LEGION_TEST_ENVOY_CAPTURE_DIR="$PWD/packages/daemon/internal/notify/testdata/sessions"
GOGC=20 GOMAXPROCS=2 go -C packages/daemon test -count=1 -timeout 3m ./internal/testenvoy -run '^TestCapturePinnedListenerSessionShapes$' -v
```

The helper sets its local `RIG_LISTENER_URL` from `listener.BaseURL()`.
It writes `RIG_AUTH_HEADER_FILE` from that listener's own `Token()`, with mode 0600, in `t.TempDir()` under `TMPDIR`.
It never saves that file with the evidence, and the test cleanup removes it.
The token never appears in a command argument or the capture manifest.
Curl loads no user configuration and bypasses proxies for the local fixture.

The successful capture is equivalent to:

```sh
curl --disable --noproxy '*' --connect-timeout 2 --max-time 5 -fsS -H @"$RIG_AUTH_HEADER_FILE" "$RIG_LISTENER_URL/v1/sessions?include=unresponsive"
```

The real method refusal includes status and headers, and deliberately omits `-f`:

```sh
curl --disable --noproxy '*' --connect-timeout 2 --max-time 5 -sS -i -X POST -H @"$RIG_AUTH_HEADER_FILE" "$RIG_LISTENER_URL/v1/sessions?include=unresponsive"
```

Each curl has a five-second limit and a seven-second process context.
The state waits each have a 30-second limit; the command bounds the test binary at three minutes.
No capture is claimed until that command succeeds and writes `capture.json` beside the bodies.

## Files written by the capture

| File | Origin and interpretation |
| --- | --- |
| `empty.json` | Actual 200 body before a session registers. |
| `live.json` | Actual 200 body after `ses_capture` registers and claims `legion-legion-legion-1-implementer` through `/v1/roles/set`. |
| `unresponsive.json` | Actual 200 body for the same registration after its live window; the helper checks the unchanged `last_seen` and role. |
| `gone.json` | Actual 200 body after the session has disappeared past its gone horizon. |
| `method-refusal.http` | Actual POST response, including its 405 status, headers and `listenerwire.APIError` body. |
| `capture.json` | Listener and grants pins, capture time, configuration and exact curl commands from that successful run. |
| `constructed-truncated.json` | Constructed fault: the captured live array with its closing bracket removed. |
| `constructed-malformed.json` | Constructed fault: the captured live array prefixed with `!`. |
| `constructed-non-array.json` | Constructed fault: the first object from the captured live array, without its enclosing array. |

The helper uses invented session, role, host, directory and title values from the start.
It preserves the real registration timestamps so the live and unresponsive readings remain correlated.
It refuses to save a response containing the listener's bearer.
The three `constructed-*` derivatives are not listener answers, even though their source array was captured.

## Constructed 503 inputs

These two files are explicitly constructed transport-fault inputs, not live captures:

| File | Status and headers to serve | Source shape |
| --- | --- | --- |
| `constructed-refilling.json` | 503; `Content-Type: application/json`; `Retry-After: 5` | `listenerwire.APIError`, with the code and error from the pinned listener's `cmd/listener/api.go::writeListRefilling`. |
| `constructed-bus-unavailable.json` | 503; `Content-Type: application/json`; `Retry-After: 1` | `listenerwire.APIError`, with the prefix from `writeBusUnavailable` and the constructed cause `nats: disconnected`. |

Serve the captured list files with status 200 and `Content-Type: application/json`.
Serve each malformed or non-array derivative with status 200 too, so the client must reject the body rather than relying on an HTTP failure.
Read `method-refusal.http` with `http.ReadResponse` to replay its actual status, headers and body.
Neither a 503 fault nor the method refusal is an empty successful list.
