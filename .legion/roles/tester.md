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
  The tests of `cmd/cipher`, `cmd/cipher-helper` and `internal/cipher/helper` in `packages/envoy` fail there, and `internal/dispatch/pmdoc`'s timing tests read `+Inf` times: cite CI's run at the head for each one it runs, and run the others outside the pod, through the deployment repository's `legion/remote-test/legion-remote-test.sh` at the pushed head.

- **In the pod**, set `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` to `$LEGION_TEST_PG_DSN`.

- For Bazel in the pod, use the [pod bounds](../../docs/testing/running-tests-with-bazel.md#bazel-in-a-legion-pod).

- **Heavy runs outside the pod and CI** use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it, and write no Job runner of your own.

- **No test of a prompt's words.**
  A test that compares the words of a role prompt, a skill or a task agent is a circular test.
