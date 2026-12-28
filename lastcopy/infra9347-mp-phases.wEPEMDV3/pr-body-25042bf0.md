**Outcome:** Dispatch’s multiprocess tests repeat less startup and shutdown work without changing production code.

**Why:** INFRA-9347. Rolling cases waited for a reader the fixture had not configured, and every unstamped child read its entire executable again to identify its build. The stale-schema case also slept after each refused write.

**Change:** Use the existing link-time build stamp and configure the real JetStream reader for the affected rolling fixtures. Keep unstamped release coverage and the default stream fixture unchanged. Keep the six parked page scenarios independent, wait for a new two-process build announcement pass, and let the same WebSocket confirm that the receiver handled each newly applicable stale write.

**Proven by:** Native Go tests used real Dispatch executables, PostgreSQL 18, WebSockets and NATS JetStream. The tester observed eight pair restarts after page setup and all refusal stages. The fault controls failed at the intended assertions, including a migration that exited zero but reported the wrong executable identity.

**Not proven:** The three uncached exact-head timing runs and exact-head Bazel developer checks are still pending.

## Verification

- `go test -p 4 -tags=multiprocess -count=1 -timeout=300s -json -parallel=4 -run '<five affected cases, outbox, companion schema and plain release cases>' ./cmd/dispatch`: eight top-level passes. The final stale-schema check and separate two-build release receipt test also passed.
- `git diff --exit-code 1ea46dc5 -- .bazelrc bazel/test-case-exceptions.tsv bazel/test-size-exceptions.tsv bazel/casecap/fragments/packages/envoy/cmd/dispatch/dispatch_multiprocess_test.tsv packages/envoy/cmd/dispatch/BUILD.bazel`: no changes to test target, limits or exception rows.
