# Time the test inventory with a Go-only change and a TypeScript-only change

Candidate: [#13367](https://github.com/cybermonklabs/legion/pull/13367), `3372f84835be05728e0bcda74702cbb45275769c`. Main: `b4008b054202fdb5e3e4ae73d4a61d527a1aac89`. Run the two arms once each on the same native amd64 build class (`build-nosandbox`, 7 CPUs requested and limited, 16 GiB). Avoid node `hg8q`. Use the deployment's `legion/remote-test/legion-remote-test.sh` in `--sh` mode.

Both arms use the candidate merged into pinned main as the trusted change base. `LEGION_BASE_SHA` points to that clean tree, not the original main commit: comparing directly to original main would also include the checker's JavaScript changes and would not test the Go-only skip. The script verifies both inputs are ancestors and that each arm changes exactly one tracked file, then times only `bazel/test-inventory.sh --rules ...` with the same 360-second limit as `graph-checks.sh`. Do not reuse one arm's rule graph in the other.

| Arm | One change | Expected Bun evidence |
| --- | --- | --- |
| `go` | Append a newline to `bazel/casecap/check.go` | `no launch inputs or registration sources changed`; no Bun source comparison |
| `ts` | Append a newline to `packages/dispatch/e2e/release-smoke.test.ts` | Positive command and source counts; no new Bun timeout failure |

Inputs beside this request:

- `inventory-arm.sh` SHA-256 `a6dd24a697d02ff4c7c9e43969c7f80f9e5ed36e9119fe0b591b6eee1a166d18`.
- `run-timing.sh` takes the candidate, main, arm, and path to the deployment's launcher. From a directory containing the two scripts, run `bash ./run-timing.sh 3372f84835be05728e0bcda74702cbb45275769c b4008b054202fdb5e3e4ae73d4a61d527a1aac89 go /absolute/path/to/legion/remote-test/legion-remote-test.sh`, and run the same command with `ts` instead of `go`.

Return the cluster run identifier, `identity.log`, `result.log` (whole inventory-stage wall time and exit status), and complete `inventory.log` from each arm. Retain the rule graph if either arm fails. Distinguish an unrelated budget or inventory failure from a Bun diagnostic; a missing Bun summary is not a pass. If either measured stage takes over 60 seconds, do not mark the cost criterion met.
