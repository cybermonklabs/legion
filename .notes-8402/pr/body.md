**Outcome:** Dispatch's server image can run V8, so the server can later read and write Markdown with the document editor's own code.

**Why:** INFRA-8402. Today the server parses and writes Markdown with Go code of its own, which must give the same result as the editor in every case. Running the editor's code in the server needs a JavaScript engine in the server's process.

This pull request opens with its first part: V8 in the server's program, and the setting that starts it. The editor's code (from #22357), its limits and their tests follow here. It waits for INFRA-10564's go-ahead before it merges; if that is a no, this is closed.

**Change:**
- `DISPATCH_EDITOR_CODE=on` starts V8 when the server starts, and the server logs the result. `off`, the default, starts none. Any other value refuses startup.
- A server with `on` refuses to start, and says why, when its build holds no V8 or V8 does not start.
- The release image's `envoy-dispatch` holds V8. Zig, which Bazel already uses for C++, compiles and links it in the image's build stage. No other program of the image holds it.
- A build without the Go tag `editorengine` needs no C++ compiler and compiles no V8, so a developer's `go build`, the other programs and the tests build as before.

**What it costs in size,** on the same commit of `main` without and with V8 (bytes):

| | amd64 before | amd64 after | arm64 before | arm64 after |
|---|---|---|---|---|
| Server image | 1,013,051,518 | 1,110,403,403 (+9.6%) | 983,470,276 | 1,079,820,101 (+9.8%) |
| `envoy-dispatch` | 284,003,009 | 381,351,672 | 262,977,876 | 359,323,744 |

`github.com/tommie/v8go` requires its library for all seven of its platforms, so each `go mod download` of `packages/envoy` (six Dockerfiles and `bazel/go/module-proxy.sh`) fetches about 240 MB more.

**Jobs this changes:** the job that builds the server's image also fetches Zig and links V8. In Bazel, `//packages/envoy/internal/dispatch/editorengine:editorengine_v8_test` and `//packages/envoy/cmd/dispatch:dispatch_editor` are the two targets that compile V8.

**Proven by:**
- [Run 53249297019](https://github.com/cybermonklabs/legion/actions/runs/53249297019) built the server's image on both architectures and started it three times. `on` logs `"dispatch: the editor's code runs","engine":"15.8.62.84-v8go: V8 RUNS"`, `off` logs nothing of it, and `wrong` refuses with `DISPATCH_EDITOR_CODE="wrong" (expected on or off)`.
- In the same run Bazel compiled and linked V8 for the engine's test on both architectures, and for the server on arm64.
- [Run 53243445993](https://github.com/cybermonklabs/legion/actions/runs/53243445993) and [run 53244268667](https://github.com/cybermonklabs/legion/actions/runs/53244268667) give the sizes. Of the image's 13 Go programs, `go version -m` names v8go in `envoy-dispatch` alone.

**Not proven:** the editor's code in V8, its answers against Bun and its limits. They come with the later commits of this pull request.

## Contract change census

`DISPATCH_EDITOR_CODE` is a new setting of Dispatch's server. `settings_editor_code.go` declares it, and `boot_config_documents.go` is its one reader. No deployment sets it, so the default `off` holds and no rollout order is needed.
