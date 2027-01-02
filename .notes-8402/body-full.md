**Outcome:** Dispatch's server can read, edit and write Markdown with the document editor's own code, behind a switch that is off.

**Why:** INFRA-8402. Today the server parses and writes Markdown with Go code of its own, which must give the same result as the editor in every case. This pull request lets the server run the editor's code itself, in V8 inside its own process.

Chain: this stands on #22357 (INFRA-10564), which brings the editor's code as one script, and merges after it. It also waits for INFRA-10564's go-ahead; if that is a no, this is closed.

**Change:**
- `DISPATCH_EDITOR_CODE=on` starts the editor's code when the server starts. Each instance reads, edits and writes a fixed text, and the server starts only if every answer is the one that Bun gave at build time. It logs the result. `off`, the default, starts nothing. Any other value refuses startup.
- A server with `on` refuses to start, and says why, when its build holds no V8, when an answer differs, or when the container has no room for one instance.
- A new package, `internal/dispatch/editorengine`, answers calls of the editor's code. Nothing calls it yet: the later parts of INFRA-8402 do.
- Four limits hold for each call: 128 MiB of heap, 33 s of CPU, 16 MiB of request, and V8's own stack limit. A call past a limit ends with an error, its instance is thrown away, and another starts in the background. Six instances run at most, so that their heaps stay inside V8's 4 GiB for one process.
- Large texts do not hold up small edits. A large request, from 128 KiB, or from 512 KiB where it writes a tree, first waits for one of three places among the six instances. Each of the two sizes holds an instance for about 40 ms with an ordinary text.
- V8 runs without its top compiler, TurboFan, and the one below it, Maglev, puts no function into another. With either, a hot loop can lose its check for a stop, and then a call passes its memory limit and can end the process. Without them, the highest heap measured for such a call is 519 MB, and six of those fit in V8's 4 GiB. A loop that calls nothing still looks for a stop only once in so many rounds, more in a larger function, so a test keeps each function of the editor's code below 4 KB of bytecode.
- The release image's `envoy-dispatch` holds V8; no other program of the image does. A build without the Go tag `editorengine` needs no C++ compiler and compiles no V8, so a developer's `go build`, the other programs and the tests build as before.

**What it costs in size,** in bytes, without and with this change:

| | amd64 before | amd64 after | arm64 before | arm64 after |
|---|---|---|---|---|
| Server image | 1,013,051,518 | 1,117,823,795 | 983,470,276 | 1,086,379,770 |

`github.com/tommie/v8go` requires its library for all seven of its platforms, so each `go mod download` of `packages/envoy` (six Dockerfiles and `bazel/go/module-proxy.sh`) fetches about 240 MB more.

**Jobs this changes:** the job that builds the server's image also fetches Zig, builds the editor's script with Bun and links V8. In Bazel, the targets under `//packages/envoy/internal/dispatch/editorengine` and `//packages/envoy/cmd/dispatch:dispatch_editor` are the only ones that compile V8.

**Proven by:**
- [Run @RUN@](https://github.com/cybermonklabs/legion/actions/runs/@RUN@), on amd64 and arm64:
  - The server's image builds. In a container of 24 GiB, `on` starts six instances that answer the fixed text as Bun does, `off` starts nothing, and `wrong` refuses.
  - In that image's container the limits' tests pass: memory in one instance and in all six at once, a call that never ends, and a very deep recursion. Each ends with an error, the next call succeeds and the process goes on. The largest texts that Dispatch accepts, of six kinds, are read and written. Small calls answer while large ones never end.
  - `bazel test //packages/envoy/internal/dispatch/editorengine/...` passes. It compares V8 with Bun on the 437 texts of `fixtures.json` and the 43 cases of `splices.json`.
- Seven controls break one rule each and need the matching test to fail: an answer that stays in its instance, a memory limit counted once for each instance, a passed limit that is not reported, a stopped instance that is not replaced, TurboFan left on, Maglev's inlining left on, and large calls that take every instance.
- `go version -m` over the image's programs names v8go in `envoy-dispatch` alone.

**Not proven:** the editor's code on production's documents. INFRA-10564 measures that. Two slow shapes of text are repaired in changes of their own before the switch goes on: long tables (#23404), and one long paragraph of many lines, links or marks. One round of the limits' tests was once killed by a signal on a GitHub runner, with no message and no known cause. It has not come back in 510 later runs of that Bazel target, 300 of them beside all the controls as in the first one, with at least 9 GB of memory free.

## Contract change census

- `DISPATCH_EDITOR_CODE` is a new setting of Dispatch's server. `settings_editor_code.go` declares it, and `boot_config_documents.go` is its one reader. No deployment sets it, so the default `off` holds and no rollout order is needed.
- `editorengine` calls `dispatchEngine.install`, `.ready` and `.call` of `packages/proof-editor/src/engine-host.ts`, which #22357 adds. It is their only caller in Go, and both are built from one commit.

## Verification

- `bazel test //packages/envoy/internal/dispatch/editorengine/...`, on amd64 and on arm64: "Executed 12 out of 12 tests: 12 tests pass."
- The same package's tests in the built image, in a container of 24 GiB, on amd64 and on arm64: 24 tests pass and none fails. They leave out `TestWithoutALimit`, which is the control that `TestEachLimitIsNeeded` starts. In the same image, the test of the memory limit fails against an engine that does not report a passed limit, as it must.
- `go version -m` names v8go for `envoy-dispatch`, and for none of the image's 13 other programs, on amd64 and on arm64.
- `bazel test //packages/envoy/cmd/dispatch:dispatch_test` on the build cluster, at this head: @DTEST@

Checks: `dispatch results --issue INFRA-8402` at @HEAD@
