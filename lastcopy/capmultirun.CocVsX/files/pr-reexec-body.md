## Outcome

A Go test whose `TestMain` hands its whole run to a re-executed copy of the test binary now passes under the case cap, and that copy's cases are capped like any other. `//packages/daemon/internal/launcher:launcher_test` and its shards fail on main with `case cap: no framed package PASS from Go testing.M.Run`.

## Why

INFRA-9347's case cap (#12568) has the rules_go test main ask `testing` for framed output, and it took that request out of the environment before `TestMain`. The launcher's `TestMain` (`main_test.go`, `runWithLinuxScratch` in `roleinit_temporaries_linux_test.go`, under `LEGION_TEST_LAUNCHER_SHORT_SCRATCH=1`) re-executes the binary in a user namespace and exits with its status without calling `m.Run`. So the copy that runs every case ran unframed, and the converter saw only an unframed `PASS`. CapSweep's record N1 has the four failing CI runs and the passing control run without #12568.

## Change

- `patches/rules_go-case-cap.patch`: the framing request stays in the environment until the binary's tests start. The generated test main passes `testing.MainStart` a `caseFrameDeps` that embeds `testdeps.TestDeps`. Its `ImportPath`, which `testing` calls when the tests start and not before, removes the request (`bzltestutil.EndCaseFraming`). A copy of the binary that `TestMain` starts before the run frames its own run, and the converter records and caps its cases.
- A process that a test starts during the run, from the live environment, still gets no framing. A helper that writes to the run's stdout therefore adds no frames to the stream, and every refusal of the converter stays as it was. Two shapes still carry the request into the run: a copy of the binary that `TestMain` starts before the run and that keeps running during it, and an `os.Environ()` snapshot taken in `TestMain` and passed to a process a test starts. The scan below found no package that does either.
- The request is renamed from `LEGION_GO_CASE_FRAME` to `GO_TEST_CASE_FRAME`. It is now visible to `TestMain`, and `fixtureenv.Guard` captures every `LEGION_` variable that it removes and `fixtureenv.Live` sets it again inside a test, which would arm framing for that test's helpers. No code outside the patch reads either name (`git grep` at main `b4d9d574`).
- New `//bazel/go:case_cap_reexec_test`: its `TestMain` hands the run to a re-executed copy, and one case starts a helper copy that shares the run's stdout. It fails if the copy runs unframed (the launcher's failure) and if the helper adds frames.

## Packages whose `TestMain` starts the test binary before the run

Only `packages/daemon/internal/launcher` (`runWithLinuxScratch`). Scope: a Go AST walk of all 198 `TestMain` functions at main `b4d9d574`, following calls to same-package functions and to function variables assigned in the package, for `exec.Command`, `exec.CommandContext`, `syscall.Exec`, `unix.Exec`, `syscall.ForkExec` and `os.StartProcess`. It found the launcher (the known positive, reached through the `runWithSandboxScratch` variable). The other hits start other programs (`codegraph` in `cmd/legion`, `jj` in `daemon`, `sh` in `shim`, `go build` in `ci-size` and `gosplit`, `npm` in quality `tools`), or run only in a process that a test started during the run (the launcher's session-peer stand-in, `omprpc`'s descriptor and peer helpers). No Go file that main changed from `b4d9d574` to `ea856327` adds or changes a `TestMain` or a self-execution.

## Proven by

The rules_go test-main template from each patched rules_go 0.65.0 tree, executed with the real generator code and compiled with `testing/internal/testdeps` swapped for a stand-in (the go command refuses that import outside the standard library). Each binary ran through the real `bazel/go/wrapper.sh` on the Bazel route (`GO_TEST_WRAP=1`, framing by environment) and the real checker. "Old" is main's patch (as #13329 left it, unchanged since); "new" is this patch.

| Control | Old | New |
| --- | --- | --- |
| `case_cap_reexec_test.go` itself | exit 2: `no framed package PASS from Go testing.M.Run`, no rows | exit 0: 3 rows from the re-executed copy, completion footer |
| The same with a converter whose `EndCaseFraming` does nothing | n/a | exit 2: `unfinished Go cases: TestHelperSharesTheRunsOutput` (the helper's frames entered the stream) |
| Planted `TestMain` that re-executes the binary, fast cases | exit 2: `no framed package PASS` | exit 0, 4 rows and the footer |
| The same, a 61 s case in the re-executed copy | exit 2: `no framed package PASS` | exit 1: `["TestChildSleep"] took 61.010316004 s; cap 60 s (default)` |
| Planted helper that shares the run's stdout, started during the run | exit 0 | exit 0 (with a no-op `EndCaseFraming`: exit 2, `unfinished Go cases: TestHelperSpawn`) |
| `go test ./go/tools/bzltestutil`, `go vet` | ok | ok |
| `go test` of `bazel/casecap` (`check_test.go`) | ok | ok |

The patch applies to rules_go 0.65.0 after `rules_go-action-memory.patch` (`git apply --check`); its hunk headers and `index` ids come from `git diff` of the patched tree.

## Not proven

- No local Bazel run (local Bazel use is paused on this machine to save disk). A cluster run at this head covers every `launcher_test` shard, `//bazel/go:case_cap_reexec_test` and the existing case-cap targets; CI covers them too. Until that run, the launcher itself is shown only through the planted copy of its mechanism above.
- The template's `caseFrameDeps` compiled here only against the stand-in `testdeps`; Bazel compiles it against the real one in every Go test action.
