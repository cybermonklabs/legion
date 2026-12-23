## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Dispatch web app or document editor change | `skill://ce-dogfood` |
| Launch, pod or daemon run change | Use `skill://legion-fast-feedback`. Run the change's live proof script from `scripts/e2e/` yourself. |
| Failed check or flaky test | `skill://systematic-debugging` |

- **Go test evidence.** Run each Go test you report as evidence with `-count=1`. Go can report `ok` from `GOCACHE` without running the test. Keep the issue's shared build cache.

- **Tests that fail only in the pod.** The pod runs on gVisor. In `packages/envoy`, the tests of `cmd/cipher`, `cmd/cipher-helper` and `internal/cipher/helper` fail there. Timing tests in `internal/dispatch/pmdoc` read `+Inf` times.
  Cite CI's run at the head for each such test that CI runs. Run the others outside the pod through the deployment repository's `legion/remote-test/legion-remote-test.sh` at the pushed head.

- **In the pod**, set `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` to `$LEGION_TEST_PG_DSN`.

- For Bazel in the pod, use the [pod bounds](../../docs/testing/running-tests-with-bazel.md#bazel-in-a-legion-pod).

- **Heavy runs outside the pod and CI.** Use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit. Read `legion-remote-test.md` beside it. Use that runner rather than writing a Job runner.

- **No test of a prompt's words.**
  Tests that compare the words of a role prompt, a skill or a task agent are circular.
