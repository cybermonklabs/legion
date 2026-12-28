## Outcome

A Go test whose `TestMain` calls `m.Run` more than once now passes under the 60 s case cap, and every case of every run is still capped. Main is red without this: `//packages/envoy/internal/cipher/proxy:proxy_test` fails in all three shards with `case cap: unexpected framed run`.

## Why

INFRA-9347's case cap (#12568) made the rules_go converter treat the first framed package `PASS` as the end of the stream. The proxy's `TestMain` runs the suite once per HTTP version (`rig_test.go`), so the first case of the second run was refused. Go allows more than one `M.Run` call (go.dev/issue/23129).

## Change

- `patches/rules_go-case-cap.patch` (`go/tools/bzltestutil/casecap.go`): each run ends at its own framed package terminal (`PASS` or `FAIL`), and a case event after a terminal starts the next run. Each case of each run writes its own record row, so `//bazel/casecap:check` caps it with its listed or default cap. The checker already accepts repeated Go case rows; it is unchanged.
- A binary that exits 0 still fails the cap check when a run ends in `FAIL` (logged as `a framed package FAIL from Go testing.M.Run, but the test binary exited 0`), the last run has no framed `PASS`, a case is unfinished at a run's terminal or at the end, or a framed event is out of order.
- `case_cap_clock_test`: the fixture's `TestMain` runs its suite twice through `testwait.Run`, and the case waits 1.2 s in the second run only. So the 1 s fixture cap fails only if a later run's case is capped, and the 2 s twin passes only if the converter accepts two runs.

## Packages that run `m.Run` more than once

Only `packages/envoy/internal/cipher/proxy`. Scope: a Go AST scan at main `d7bc1e41` of all 198 `TestMain` functions in the 205 Go files that contain `func TestMain(`, and of the 59 other functions that take a `*testing.M` or a no-argument function parameter (testwait.Run, testnats.Main, cmdtest.Main, storetest.Main*, mergewindowtest.Main, testpg.Main, testbuild.Main, testcheckout.Main, testgit.Main, pulumitest.Main, tlstimeouttest.RunBehindAClosingProxy and local helpers). It looked for more than one call site that runs the suite, or such a call inside a loop or closure. The scan flagged the proxy (the known positive, through `testwait.Run` in a `range` loop). Every other `TestMain` and helper runs the suite once. No Go file that main changed from `d7bc1e41` to `8233a446` adds or changes a `TestMain` or a suite-runner call.

## Proven by

All runs below go through the real `bazel/go/wrapper.sh --native`, the rules_go converter built from rules_go 0.65.0 with this repository's patches applied in order (its `bzltestutil` is byte-identical to the patched copy in two local Bazel output bases), and the real checker built from `bazel/casecap/check.go`. "Old" is the converter from main's patch; "new" is from this patch at `bbb9c862`.

| Control | Old | New |
| --- | --- | --- |
| `proxy_test`'s package, whole suite, with a private PostgreSQL 16 | exit 2: `unexpected framed run for TestTheAnthropicKindCarriesTheAdminAPIAlone`, 302 rows, no completion footer | exit 0: 604 rows (each of 302 cases twice, all pass), completion footer, slowest case 21.1 s on a loaded shared machine |
| Planted `TestMain` with two `m.Run` calls, 61 s case in the second run only | exit 2: `unexpected framed run for TestFast` | exit 1: `["TestSecondRunSleep"] took 61.047703585 s; cap 60 s (default)` |
| The same with fast cases | exit 2: `unexpected framed run for TestFast` | exit 0, 6 rows (3 cases twice) and the footer |
| The same, a case fails in run 1, run 2 passes, `TestMain` exits 0 | exit 2: `unexpected framed run for TestFast` | exit 2: `a framed package FAIL from Go testing.M.Run, but the test binary exited 0`, no footer |
| The changed clock fixture under a 1 s / 2 s fragment | exit 2 / 2 | exit 1 (`took 1.200103137 s; cap 1 s`) / 0 |
| `go test ./go/tools/bzltestutil` (`TestCaseClockRequiresRunnerCompletion`) | `every run` and `run without cases` fail (`unexpected framed run for TestOne`, `multiple framed package terminals`) | pass, with the `unterminated run`, `failed run` and `case across runs` rows refused |
| `go test` of `bazel/casecap` (`check_test.go`) | pass | pass |

The patch applies to rules_go 0.65.0 after `rules_go-action-memory.patch` (`git apply --check`), and it is byte-identical to `git diff` of the patched tree.

## Not proven

- No local Bazel run: local Bazel use is paused on this machine to save disk. CI at this head runs `//bazel/go/testdata/wrapped:case_cap_clock_test`, `:case_cap_stream_test`, `//packages/envoy/internal/cipher/proxy:proxy_test` and its shards and, because the rules_go patch is an input of every Go test action, every Go test.
- The Bazel-generated test main (`ForceCaseFraming` before a user `TestMain`) was exercised only through CI's runs above. The local runs use the native adapter, which reaches the same converter code through `-test.v=test2json`.
