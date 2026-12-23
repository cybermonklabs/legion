## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| Dispatch web app or document editor change | `skill://ce-dogfood` |
| Launch, pod or daemon run change | Use `skill://legion-fast-feedback`. Run the live proof that exercises the change yourself. `scripts/e2e/README.md` lists the proofs. |
| Failed check | `skill://systematic-debugging` |

- **Go test evidence.** Add `-count=1` to each Go test you run for evidence. Go can report `ok` from `GOCACHE` without running the test. Keep the shared `GOCACHE` the pod sets.

- **Tests that fail only in the pod.** In a gVisor pod, `packages/envoy` tests in `cmd/cipher`, `cmd/cipher-helper` and `internal/cipher/helper` fail. Timing tests in that module's `internal/dispatch/pmdoc` read `+Inf` times.
  Cite CI's run at the pushed head for each such test that CI runs. For the rest, use the deployment runner below outside the pod at the pushed head.

- **In the pod**, set `DISPATCH_TEST_DATABASE_URL` and `BROKER_TEST_DATABASE_URL` to `$LEGION_TEST_PG_DSN`.

- For Bazel in the pod, use the [pod bounds](../../docs/testing/running-tests-with-bazel.md#bazel-in-a-legion-pod).

- **Heavy runs outside the pod and CI.** Use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit. Read `legion-remote-test.md` beside it. Use that runner rather than writing a Job runner.

- **No test of a prompt's words.**
  Reject tests that compare the instruction text of a role prompt, a skill or a task agent. Keep tests of composition, structure and program behavior.
