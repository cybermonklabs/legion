# Running tests with Bazel

Every modelled Go test, Bun suite, and shell or Python harness has a Bazel target in the `BUILD.bazel` beside its code, and CI selects and runs them through Bazel alongside plain `go test` and `bun test`:

```sh
bazel test //packages/daemon/internal/api:api_test                 # one Go test target
bazel test --config=race //packages/envoy/internal/bus:bus_test    # under the race detector (also --config=e2e, memory, multiprocess, natslive, pulumilive, serverchange, smoke, twobuild)
bazel test //packages/contracts:bun_test //packages/contracts:typecheck  # Bun tests and package scripts
bazel test //.github/scripts:check_workflow_files_test             # one shell harness
bazel run //:gazelle                                               # refresh Go BUILD.bazel files after adding, removing, or changing Go files or imports
bazel/affected.sh origin/main HEAD                                 # test targets bazel-diff reaches from base to head (hashes both commits, stores nothing between runs)
bazel/test-inventory.sh                                            # check every tracked test file belongs to a Bazel test target
```

Run `bazel run //:gazelle` whenever a Go change adds or removes a file or changes imports:
`ci.yaml`'s `lint` job runs `bazel run //:gazelle -- -mode=diff` and `bazel/test-inventory.sh` on every non-draft run and fails on drift.
Every test target declares its non-source reads in `data` (a Bun target copies its declared files into `$TEST_TMPDIR` before running, so an undeclared read fails);
targets that cannot run sandboxed carry `tags = ["no-sandbox"]` (and `requires-network` where they pull) and still list all inputs in `data`.
A test that invokes the host `go` and inherits CI's `GOCACHE` needs `no-sandbox` when that cache is outside the sandbox's writable directories.
The worker image carries Bazel:
`bazel` and `bazelisk` on its `PATH` are the bazelisk of the `bazelisk` row of `.github/ci-tools.yaml`, and its `~/.bazeliskrc` points bazelisk at `/opt/bazelisk`, which holds the Bazel `.bazelversion` pins, so bazelisk runs that version with no download.
A Bazel at another version is not there and cannot be downloaded there:
set `BAZELISK_HOME` to a directory of your own under `$TMPDIR` for it.
In a Legion pod, pass `--output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m` and `--jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048` on single targets and run `bazel shutdown` when done (`skills/legion-worker/references/tools.md`).

## Declared tools and service inputs

`//bazel/tools:defs.bzl` exports `tool_attributes(names)`, returning `data` and `env` for a target.
Merge those fields into the target and put `--run_under=//bazel/tools:with_tools` in that suite's Bazel flags.
The wrapper is not a global setting.
The Go `go_test` and `go_test_part` macros also accept `tools = [...]` and merge those fields for the caller.
A part never inherits its base target's tool activation; it names its own `tools`.
A browser or shell suite can use the same interface without changing the Go macros.
The tool names are `bun`, `bun_checkout`, `go`, `go_modules` and `postgresql`:

- `bun` declares the binary pinned by `.bun-version` and `.github/ci-tools.yaml`.

- `bun_checkout` declares `//:bun_install_inputs` and `@bun_checkout//:install`, an archive of the existing frozen, script-free `@bun_deps` install, with sorted members and fixed mtimes and owners, its member list and SHA-256.
  After Bun installs into the private `@bun_deps` tree, its creator completes missing cyclic peer-bin links from the resolved package links and their `bin` metadata.
  It preserves existing links and refuses ambiguous providers instead of resolving dependency versions again.
  Archive creation and verification never repair the input tree.
  The wrapper runs `bazel/tools/bun-checkout.sh`, which publishes missing dependency trees under a checkout-specific lock and verifies every installed tree against that archive before executing the test.
  Verification includes file bytes, links, extra entries and modes, except the directory setgid bit inherited from some build volumes.
  It still detects executable-bit changes and setgid changes on regular files.
  A stale or modified developer install is refused, not trusted or overwritten.
  A workflow whose earlier steps read `node_modules` runs the same publisher first: `bazel run //bazel/tools:publish_bun_checkout` publishes the same archive into the checkout the command runs from, and refuses as the wrapper does.

- `go` declares `//bazel/tools:go`, with the complete SDK selected by `go.work`, not only the `go` executable.
  The wrapper puts it first on `PATH` and sets its `GOROOT`.
  A target that runs host Go also declares `//:go_work` and its source inputs.

- `go_modules` declares `@go_module_proxy//:proxy`, the Go modules a test's `go` command reads, in GOPROXY file layout.
  The repository rule fetches them with the `go.work` SDK: every module `go mod download` names for `go.work`, and for each module of `go.work` alone with `GOWORK=off`, and every module the build of each tool in its `tools` attribute needs, which `go install -n` resolves without compiling.
  It copies only `go.work`, `go.work.sum` and each module's `go.mod` and `go.sum` into a workspace of its own, so a source change does not fetch the modules again.
  `go` checks each module against `go.sum`, or a tool's module against the checksum database, so the bytes do not depend on the proxy that served them.
  The fetch reads the environment's `GOPROXY`, else `https://proxy.golang.org`, and fails naming each module it cannot download.
  The repository keeps only the download cache, without the extracted trees and the checksum database's tiles, and lists each module's path, version and sums in `modules.json`.
  The wrapper sets `GOPROXY` to that directory alone, with no network fallback, `GONOPROXY=none`, `GOSUMDB=off` and `GOTOOLCHAIN=local`, adds `-modcacherw` to `GOFLAGS`, and puts `GOMODCACHE` and `GOCACHE` under `$TEST_TMPDIR`, so the test never reads the job's caches.
  A target whose `go` command reads modules declares `go_modules` beside `go`.

- `postgresql` declares the locked PostgreSQL 18 clients and matching libpq, including all unpacked package files and executable wrappers.
  `PGBIN` and `PATH` select those clients ahead of a runner's older installation.
  Their system-library prerequisite is Ubuntu 24.04 on Linux x86_64 or arm64; the repository resolves those clients' actual library closure, watches the resolved files, and declares their byte digests in `host-runtime.json`.

The wrapper resolves `LEGION_TOOL_PATH`, `LEGION_TOOL_FILES` and `LEGION_TOOL_DIRS` as runfiles before it executes the test.
Tool declaration alone does not install or start a service.
The CI configuration passes `LEGION_RUNNER_TOOLS`, `LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS` as test inputs.
`setup-bazel` and `bazel-test` write them using the versioned canonical encoding described in `.github/ci-notes/ci-caches.md`.
Service connection addresses remain ordinary connection settings, never proof that a job-owned service belongs to a target.

The Go macros and shell `harness_test` and `step_test` macros accept the per-target `cacheable` opt-out of automatic `external` tagging.
No target currently uses that opt-out.
A later opt-out requires both target-owned service lifecycle from declared inputs and a matching scheduled comparison for the target's current configuration.
An explicit `external` tag supplied on that target still wins; a part's opt-out is its own and is not inherited from the base target.
