# Running tests with Bazel

Every modelled Go test, Bun suite, and shell or Python harness has a Bazel target in the `BUILD.bazel` beside its code, and CI selects and runs them through Bazel alongside plain `go test` and `bun test`:

```sh
bazel test //packages/daemon/internal/api:api_test                 # one Go test target
bazel test --config=race //packages/envoy/internal/bus:bus_test    # under the race detector (also --config=e2e, memory, multiprocess, natslive, pulumilive, serverchange, smoke, twobuild)
bazel test //packages/contracts:bun_test //packages/contracts:typecheck  # Bun tests and package scripts
bazel test //.github/scripts:check_workflow_files_test             # one shell harness
bazel run //:gazelle                                               # refresh Go BUILD.bazel files after adding, removing, or changing Go files or imports
python3 bazel/bazel_patterns.py inventory                           # CI's configured populations and unchanged executor/cache shapes
bazel/test-inventory.sh                                            # check every tracked test file belongs to a Bazel test target
```

CI's target membership and invocation flags live in `.github/ci/configurations.json`.
`bazel-shards plan` expands those patterns, preserves each source executor's contiguous share, and writes an immutable `configured-plan.json` with digest-bound label files.
Pull requests apply graph reach and the measured `.github/ci/pull-request-held-back.json` policy.
Merge groups, schedules and ordinary dispatch trains request the full eligible population; a train stays a `workflow_dispatch` event.
To inspect a local committed-head plan with an explicit comparison base:

```sh
work=$(mktemp -d)
bazel run --config=ci //tools/bazelci/cmd/bazel-shards -- plan \
  --configurations .github/ci/configurations.json --workflow .github/workflows/ci.yaml \
  --registry-mode head --base origin/main \
  --out "$work/configured-plan.json"
bazel run --config=ci //tools/bazelci/cmd/bazel-shards -- list \
  --plan "$work/configured-plan.json" --source contracts/contracts
```

`list` prints the plan digest; execution requires that same digest.
A missing, malformed, wrong-head, wrong-run or missing-group manifest is an error, not an empty selection.
Only a complete valid manifest can establish that an entry was not selected.
Native work keeps its existing commands and services; its graph declaration is not proof of a completed execution port.

Run `bazel run //:gazelle` whenever a Go change adds or removes a file or changes imports:
`ci.yaml`'s `lint` job runs `bazel run //:gazelle -- -mode=diff` and `bazel/test-inventory.sh` in a merge group and on the daily run, not on a pull request, and fails on drift.
Every test target declares its non-source reads in `data` (a Bun target copies its declared files into `$TEST_TMPDIR` before running, so an undeclared read fails);
targets that cannot run sandboxed carry `tags = ["no-sandbox"]` (and `requires-network` where they pull) and still list all inputs in `data`.
For a Bun or shell test that invokes the host Go tool, use `go_srcs` (`bazel/go/srcs.bzl`) for its repository sources.
Include its overlay sources and `//:go_work` in the test's `data` too.
A test that invokes the host `go` and inherits CI's `GOCACHE` needs `no-sandbox` when that cache is outside the sandbox's writable directories.
The worker image carries Bazel:
`bazel` and `bazelisk` on its `PATH` are the bazelisk of the `bazelisk` row of `.github/ci-tools.yaml`, and its `~/.bazeliskrc` points bazelisk at `/opt/bazelisk`, which holds the Bazel `.bazelversion` pins, so bazelisk runs that version with no download.
A Bazel at another version is not there and cannot be downloaded there:
set `BAZELISK_HOME` to a directory of your own under `$TMPDIR` for it.
In a Legion pod, pass `--output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m` and `--jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048` on single targets and run `bazel shutdown` when done (`packages/daemon/internal/prompts/roles/pod.md`).

## Declared tools and service inputs

`with_tools_test(name, test, tools)` in `//bazel/tools:defs.bzl` makes the test `name`: an `sh_test` that runs `bazel/tools/with-tools.sh`, which resolves the named tools' runfiles and then execs `test`, the wrapped test's executable, with the wrapper's `args`.
The wrapped test is in the wrapper's `data`, so its runfiles are the wrapper's; the wrapper carries the tags, `size`, `timeout`, `env` and `env_inherit` the test runs with, and the tools' data and env (`tool_attributes(names)`).
A label that the wrapper's `env` or `args` names in `$(rlocationpath)` or `$(location)` is also in the wrapper's own `data` (its `data` argument), since Bazel expands only a target's own prerequisites.
`exec` keeps the process's environment, standard output and working directory, so the wrapped test writes the `test.log` and the `XML_OUTPUT_FILE` that Bazel reads for the wrapper.
There is no `--run_under` wrapper.
The Go `go_test` and `go_test_part` macros, the shell `harness_test` and `step_test` macros (`bazel/sh/defs.bzl`) and `go_vet_darwin` (`bazel/go/defs.bzl`) accept `tools = [...]`: a target that names tools is a `with_tools_test` of that name around the test `<name>_inner`, a go_test or an sh_test.
`<name>_inner` keeps every other attribute, the run attributes too, and its tags are `ci-inner` and `manual` (`INNER_TAGS`), so no wildcard runs it alone; `.github/scripts/ci-bazel-jobs.test.sh` counts it as held by the unit that holds its wrapper.
`go_vet_darwin` passes its `tools` and its `cacheable` opt-out (below) to `step_test`.
The Go wrapper also sets `GO_TEST_RUN_FROM_BAZEL=1`, which rules_go's go_test sets only for its own run, so the binary changes to its package's directory.
A `go_test_part` whose `of` names tools reads its base from `<of>_inner` and its tags from `of`; a part takes every tag of `of` but `daily-compare`, which is each target's own.
When `data` is omitted, a part takes the data of its base go_test; explicit `data` replaces it, with the package's `all_files` and `//:bazel_pins` added.
Tool activation is per target; each part runs only the tools it names.
A suite of another kind, such as a browser suite, can call `with_tools_test` itself.
A tool the runner image does not carry is a pinned repository.
The tool names are `bun`, `bun_checkout`, `carry_typescript`, `curl`, `go`, `go_modules`, `helm`, `jj`, `jq`, `postgresql` and `util_linux`:

- `bun` declares the binary pinned by `.bun-version` and `.github/ci-tools.yaml`.

- `bun_checkout` declares `//:bun_install_inputs` and `@bun_checkout//:install`, an archive of the existing frozen, script-free `@bun_deps` install, with sorted members and fixed mtimes and owners, its member list and SHA-256.
  After Bun installs into the private `@bun_deps` tree, its creator completes missing bin links of dependencies in a dependency cycle, peers or not, from the resolved package links and their `bin` metadata.
  It preserves existing links and refuses ambiguous providers instead of resolving dependency versions again.
  Archive creation and verification never repair the input tree.
  The wrapper runs `bazel/tools/bun-checkout.sh`, which publishes missing dependency trees under a checkout-specific lock and verifies every installed tree against that archive before executing the test.
  Verification includes file bytes, links, extra entries and modes, except the directory setgid bit inherited from some build volumes.
  It still detects executable-bit changes and setgid changes on regular files.
  A stale or modified developer install is refused, not trusted or overwritten.
  A workflow whose earlier steps read `node_modules` runs the same publisher first: `bazel run //bazel/tools:publish_bun_checkout` publishes the same archive into the checkout the command runs from, and refuses as the wrapper does.

- `carry_typescript` declares `@carry_typescript//:cache`, the Bun install cache of the TypeScript that `legion-carry`'s specifier pass runs (`tools/moves/internal/tsbridge`).
  The repository rule copies that directory's `package.json` and `bun.lock`, runs the declared Bun's `install --frozen-lockfile --ignore-scripts` with the cache inside the repository, and keeps only the cache.
  It deletes the `<name>/<version>` links Bun writes beside each package's directory, whose targets are absolute paths of the output base.
  Bun checks each package against the lock's sha512 integrity, which pins its bytes.
  Bun 1.4.4 refuses a read-only cache and skips symbolic links when it copies a package out of one, so the wrapper copies the declared cache, links followed, into a writable directory under `$TEST_TMPDIR` and sets `BUN_INSTALL_CACHE_DIR` to it.
  The bridge's own `bun install --frozen-lockfile` then installs from that copy with no registry access.

- `curl` declares curl and its `libcurl4t64` from Ubuntu 24.04's archive, locked in `bazel/deb/packages.lock.json` and unpacked as the `postgresql` packages are.
  The repository declares the host libraries curl resolves in `host-runtime.json`.
  Its wrapper sets `OPENSSL_CONF` to an empty file of the repository's own (`deb_package`'s `empty_config_files`), so libcurl's OpenSSL reads no configuration file of the host.

- `go` declares `//bazel/tools:go`, with the complete SDK selected by `go.work`, not only the `go` executable.
  The wrapper puts it first on `PATH` and sets its `GOROOT`.
  It also declares `//:go_work`, the workspace and module files its go reads; a target that runs it also declares its source inputs.

- `go_modules` declares `@go_module_proxy//:proxy`, the Go modules a test's `go` command reads, in GOPROXY file layout.
  The repository rule fetches them with the `go.work` SDK: every module `go mod download` names for `go.work`, and for each module of `go.work` alone with `GOWORK=off`, and every module the build of each tool in its `tools` attribute needs, which `go install -n` resolves without compiling.
  It copies only `go.work`, `go.work.sum` and each module's `go.mod` and `go.sum` into a workspace of its own, so a source change does not fetch the modules again.
  `go` checks each module against `go.sum`, or a tool's module against the checksum database, so the bytes do not depend on the proxy that served them.
  The fetch reads the environment's `GOPROXY`, else `https://proxy.golang.org`, and fails naming each module it cannot download.
  The repository keeps only the download cache, without the extracted trees and the checksum database's tiles, and lists each module's path, version and sums in `modules.json`.
  It deletes the go command's lock files from that cache and keeps only the `Version` and `Time` of each `.info`, whose `Origin` records which source served it, so one `go.sum` gives the same bytes on every machine.
  The wrapper sets `GOPROXY` to that directory alone, with no network fallback, `GONOPROXY=none`, `GOSUMDB=off` and `GOTOOLCHAIN=local`, adds `-modcacherw` to `GOFLAGS`, and puts `GOMODCACHE` under `$TEST_TMPDIR`, so the test never reads the job's module cache.
  It puts `GOCACHE` there too, unless the target's `env` sets `LEGION_GO_BUILD_CACHE=job` and the test's environment holds a `GOCACHE`, as `--config=ci` passes the job's (`test:ci --test_env=GOCACHE`).
  Such a target keeps that build cache, and the wrapper adds `-trimpath -count=1` to `GOFLAGS`: `-trimpath` keys a module package by its module path and version rather than its directory, so the objects a job's cache fill compiled from another module cache match, and `-count=1` runs every nested `go test`.
  The daemon's `textcheck_claims_walk_test` and `textcheck_go_list_test`, Envoy's `api_source_guards_test` and the move tool's `carry_test` set it, and the text-checks job restores the build cache that `.github/workflows/ci-caches.yaml` fills for them (`.github/ci-notes/ci-caches.md#what-the-go-textcheck-trimpath-fill-builds`).
  The wrapper writes one line to the test's log naming the build cache it chose, `with-tools.sh: Go build cache job <path>` or `with-tools.sh: Go build cache private <path>`, so a run that passes an empty `GOCACHE` (`--test_env=GOCACHE=`) shows that such a target used its private cache.
  The wrapper also fills `$GOMODCACHE/cache/download` with links to every file of the closure, in real directories the test can write.
  So a `go` command that sets `GOPROXY=off` itself (the `legion-carry` build of `tools/moves/internal/carry/split_test.go`, the listing of `.github/scripts/go_build_tags.py`) still finds every module and extracts it into the test's own module cache.
  A target whose `go` command reads modules declares `go_modules` beside `go`.

- `helm` declares the helm of the `helm` row of `.github/ci-tools.yaml`: the linux-amd64 tarball from `get.helm.sh`, else its copy in the ghcr.io package the manifest's `registry:` names, held to the row's digest by the `ci_tool` repository rule of `bazel/ci_tools.bzl`.
  The row has no arm64 build, so on arm64 the repository's `helm` is a script that exits 1 naming the tool and the machine, and only a test that runs it there fails.

- `jj` declares the jj binary of the `jj` row on amd64 and the `jj-aarch64` row on arm64: the `./jj` member of the fork's GitHub release tarball, else the ghcr.io copy of that binary, held to the row's digest, which is the binary's.

- `jq` declares jq with `libjq1` and `libonig5` from Ubuntu 24.04's archive, locked and unpacked as `curl` is.

- `postgresql` declares the locked PostgreSQL 18 clients and matching libpq, including all unpacked package files and executable wrappers.
  `PGBIN` and `PATH` select those clients ahead of a runner's older installation.
  Their system-library prerequisite is Ubuntu 24.04 on Linux x86_64 or arm64; the repository resolves those clients' actual library closure, watches the resolved files, and declares their byte digests in `host-runtime.json`.

- `util_linux` declares util-linux's `flock` and `setsid` from Ubuntu 24.04's archive, locked and unpacked as `curl` is.
  Each executable of a Debian package repository is a wrapper that exports `LD_LIBRARY_PATH` as the repository's own `usr/lib/<triplet>`, and a command that `flock` or `setsid` starts inherits it.
  The util-linux package holds no library there, so that path names a directory that does not exist.

The wrapper resolves `LEGION_TOOL_PATH`, `LEGION_TOOL_FILES` and `LEGION_TOOL_DIRS` as runfiles and puts the declared tools' directories ahead of the host's on `PATH` before it executes the test.
Tool declaration alone does not install or start a service.
`.bazelrc`'s `ci` config forwards `LEGION_RUNNER_TOOLS`, `LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS` from the client environment as test inputs, in the versioned canonical encoding described in `.github/ci-notes/ci-caches.md`.
In a job that uses the remote cache, `setup-bazel` writes `LEGION_RUNNER_TOOLS`, and for the two service keys the identities of no services.
The two service keys hold a job's own services only where a step runs `runtime-inputs services --bazelrc "$RUNNER_TEMP/runtime.bazelrc"` after the services start and the test step runs `bazel --bazelrc="$RUNNER_TEMP/runtime.bazelrc" test --config=ci …`; no workflow step does so yet.
That file's lines are `test:ci --test_env=NAME=value`: `--config=ci` on the command line expands `.bazelrc`'s forwarding after every plain `test` line, so a plain line would lose, and the file applies only to a command that passes `--config=ci`.
A target whose `env_inherit` names a service key takes the client's value over the file's, so no target names one there: the API's targets inherit `LEGION_RUNNER_TOOLS` alone.
A utility of the runner image, such as `bash`, `git`, `tar`, the coreutils, `sed`, `awk`, `openssl` or `mkfs.ext4`, is not pinned:
`LEGION_RUNNER_TOOLS` hashes the bytes of each runner tool `setup-bazel` lists and the libraries each resolves, so a change to one of them changes every test's inputs under `--config=ci`.
A target that runs a runner utility missing from that list adds its name there rather than pinning it.
Service connection addresses remain ordinary connection settings, never proof that a job-owned service belongs to a target.

A test tagged `daily-compare` is registered for the scheduled comparison of its cached and fresh results (`bazel run //tools/bazelci/cmd/bazel-cache -- daily`); the registered set of a part of a job is `attr(tags, '\bdaily-compare\b', <part>)`, and no workflow step runs the comparison yet.

The Go macros, `go_vet_darwin`, and shell `harness_test` and `step_test` macros accept the per-target `cacheable` opt-out of automatic `external` tagging.
No target currently uses that opt-out.
A later opt-out requires both target-owned service lifecycle from declared inputs and a matching scheduled comparison for the target's current configuration.
An explicit `external` tag supplied on that target still wins; a part's opt-out is its own and is not inherited from the base target.
