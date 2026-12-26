# Cloud Storage process fixture

The repository cache and role-generation checks use this implementation through `cmd/fakegcs`.
The command's non-test sources use only the standard library and this package.
Cross-module callers run the command as a process; they import no daemon internal package.

## Command settings

| Flag | Default | Effect |
| --- | --- | --- |
| `-listen` | `127.0.0.1:0` | Data listener; port zero chooses an available port. |
| `-root` | empty, required | Scratch directory for object bodies and uploads. |
| `-email` | `legion-cache@example-project.iam.gserviceaccount.com` | Metadata identity and `signBlob` signer. |
| `-enable-sdk-media` | `false` | Allows unsigned SDK media GETs, including JSON `alt=media` and XML-style bucket/object reads. |
| `-control-listen` | empty, disabled | Separate loopback-IP listener for metadata controls, for example `127.0.0.1:0`. |

The first stdout line remains the data listener's `host:port`.
When controls are enabled, stderr also reports `FAKEGCS_CONTROL_ADDR=host:port`.
No control route is mounted on the data listener.
The repository cache and its burst check leave both new flags off.
Unsigned XML-style media GETs remain forbidden and JSON `alt=media` remains refused when SDK media is off.
A URL containing V4 signing parameters always takes the existing signature-verification path, including when SDK media is on.

Set only `STORAGE_EMULATOR_HOST` to the data listener to connect the Cloud Storage SDK.
The SDK chooses its unauthenticated HTTP emulator transport.
No change to `GCE_METADATA_HOST`, NATS or Cipher authentication is required.
SDK v1.71.0 uses JSON metadata GETs, JSON `alt=media` reads with `WithJSONReads`, and unsigned XML-style media GETs with `WithXMLReads`.
Both media paths accept a generation pin.
Only the live object generation is retained; a missing or replaced generation returns 404, and a failed generation or metageneration equality precondition returns 412.
Metadata PATCH supports custom metadata alone, advances `updated` and metageneration, and preserves generation, body and `timeCreated`.
SDK `ObjectAttrs.Created` therefore remains the server's creation time after a metadata change.

## Metadata controls

All control JSON bodies are single objects of at most 16 KiB.
Unknown fields, repeated fields and invalid field types return 400.
IDs contain 1–64 ASCII letters, digits, underscores or hyphens.
Generation values are positive decimal strings that fit a signed 64-bit object generation.

- `POST /_test/metadata/arm` takes `{id,bucket,object,generation,mode,timeout_ms}`.
  Mode is `hold` or `mismatch_once`; timeout is an integer from 1 through 300000 milliseconds.
  `mismatch_once` also requires `mismatch_generation` and RFC3339Nano `mismatch_time_created`, both different from the matching stored metadata.
  A successful arm returns its status with state `armed` and no fabricated request counters.
  Another arm conflicts with 409 until the previous gate is terminal and all selected handlers have finished.
- `GET /_test/metadata/status?id=ID` returns `{id,mode,state,matched,blocked,responded,cancelled,trace,overflow}`.
- `GET /_test/metadata/wait?id=ID&timeout_ms=N` returns status after a selected request actually blocks.
  Its bound is 1–300000 milliseconds, the request context and the arm deadline, whichever ends first.
  A wait timeout returns 408; a terminal gate returns 409.
  Cancelling the wait changes no gate state.
- `POST /_test/metadata/release` takes `{id}` and idempotently releases the gate.
  Unknown IDs return 404 on status, wait and release.

Only matching metadata GETs with an explicit `generation=N` selector block.
The gate waits without the storage mutex.
Media, PATCH, upload, delete and same-object unpinned authority reads remain live.
A cancelled metadata request emits no response after release.
`blocked` counts currently blocked handlers; the other counters count actual selected-handler events.
At most 16 metadata requests block, and excess selected requests return 503 with `overflow: true`.
The trace retains at most 256 events; exhausting it also sets `overflow: true` and further selected requests are refused.
Either overflow invalidates fixture setup.
States are `armed`, `holding`, `released` and `expired`.
Expiry releases waiters with a fixture-failure 503, records `expired`, and invalidates the case.
Use an arm duration above the consumer's existing I/O bound, for example 60000 milliseconds above a 30-second startup read; the fixture adds no service retry policy.

Each trace event records a sequence, operation kind, API (`json` or `xml`), method, bucket/object selectors, generation and equality preconditions, response status or cancellation.
Metadata answers also record returned generation and `timeCreated`.
The trace records only whether Authorization was present, never its value, credentials or payloads.
A released `mismatch_once` changes exactly one selected metadata answer's generation and `timeCreated`, labelled `injected_wire_fault: true`.
It does not change stored metadata or body; subsequent responses are normal.
This is an injected wire fault, not a real Cloud Storage answer.

## SDK process checks

`packages/envoy/rolegeneration/authoritytest/fakegcs_test.go` uses the actual pinned SDK and the process through the existing `cmdtest` prebuilt-binary contract.
Use the prebuilt-binary setting below so the test run does not invoke a command build.
Declare the tested-head binary using `ENVOY_TEST_BINARIES`, with command `fakegcs`, an empty `flags` list and its path relative to `TEST_SRCDIR`.
For a prebuilt at `$OUT/fakegcs`:

```sh
export TEST_SRCDIR="$OUT"
export ENVOY_TEST_BINARIES='{"command":"fakegcs","binaries":[{"flags":[],"path":"fakegcs"}]}'
GOMAXPROCS=2 go test -p=1 -count=1 -run '^(TestFakeGCSCommand.*|TestTheSuiteOnTheFakeGCSCommand)$' ./rolegeneration/authoritytest
```

Run that command from `packages/envoy`.
The command cases cover real SDK pinning and creation-time mapping, PATCH invariance, blocked and cancelled metadata, concurrent body/mutation/authority progress, release, mismatch-once, bounds and default-off signing controls.
The existing shared authority conformance suite also runs on the command process.
These checks do not establish real Cloud Storage IAM, authentication, generation authority, recovery or role-service clock-edge evidence.

## Offline command staging

Stage every non-test Go source in this package and `cmd/fakegcs` at the same paths under `internal/repocache/fakegcs` in a scratch module.
Stage no test files or testdata.
Run `go mod init github.com/sjawhar/legion/daemon` in that scratch module, then:

```sh
GOMAXPROCS=2 GOWORK=off GOPROXY=off go build -p=1 -mod=readonly -o "$OUT/fakegcs" ./internal/repocache/fakegcs/cmd/fakegcs
```

The staged sources are build inputs of this implementation, not a maintained fixture copy.
Record the consumed source paths and hashes, command integration, toolchain and binary hash alongside consumer BuildInfo and proof captures.
