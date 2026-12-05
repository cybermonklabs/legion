## In cybermonklabs/legion

- **How this repository tests.** `docs/testing.md` holds the rules of its tests. `scripts/e2e/README.md` says how each live proof runs, and which ones run only on a hosted runner. Use a change to a launch, a pod or the daemon's run on its real surface: run its live proof yourself.
- **Go tests that you report as your own evidence run with `-count=1`.** `GOCACHE` holds Go's test results, so a cached test reports `ok` with no run. Keep the issue's shared build cache.
- **A test that fails only in the pod.** The pod runs on gVisor, and `docs/testing.md` names the differences that this repository's tests meet, such as `/proc/locks`, `SigIgn` and a file held open for writing. Cite CI's run at the head for such a test.
- **No test of a prompt's words.** A test that compares the words of a role prompt, a skill or a task agent is a circular test. The size test of `packages/daemon/internal/prompts` reads sizes only.
