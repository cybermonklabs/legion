## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A change to Dispatch's web app or its document editor | `skill://ce-dogfood` |
| A change to a launch, a pod or the daemon's run | `skill://legion-fast-feedback`, and run its live proof of `scripts/e2e/` yourself |
| A check that fails, or a test that is flaky | `skill://systematic-debugging` |

- **Go tests that you report as your evidence run with `-count=1`.**
  `GOCACHE` holds Go's test results, so a cached test reports `ok` with no run.
  Keep the issue's shared build cache.

- **A test that fails only in the pod.**
  The pod runs on gVisor.
  For tests that fail under gVisor, including `cmd/cipher`, `cmd/cipher-helper` and `internal/cipher/helper` in `packages/envoy` and the timing tests of `internal/dispatch/pmdoc`, cite CI at the head where it runs them or use `"$LEGION_REMOTE_TEST"` at the pushed head.

- **In the pod**, set `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` to `$LEGION_TEST_PG_DSN`.

- **Heavy runs outside the pod and CI:** Run `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.
  Use `"$LEGION_REMOTE_TEST" --help` for other modes instead of writing a Job runner.

- **No test of a prompt's words.**
  A test that compares the words of a role prompt, a skill or a task agent is a circular test.
