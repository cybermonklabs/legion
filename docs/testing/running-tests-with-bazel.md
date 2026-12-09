# Running tests with Bazel

Every modelled Go test, Bun suite, and shell or Python harness has a Bazel target in the `BUILD.bazel` beside its code, and CI selects and runs them through Bazel alongside plain `go test` and `bun test`:

```sh
bazel test //packages/daemon/internal/api:api_test                 # one Go test target
bazel test --config=race //packages/envoy/internal/bus:bus_test    # under the race detector (also --config=e2e, memory, multiprocess, natslive, pulumilive, serverchange, smoke, twobuild)
bazel test //packages/contracts:bun_test //packages/contracts:typecheck  # Bun tests and package scripts
bazel test //.github/scripts:check_workflow_files_test             # one shell harness
bazel run //:gazelle                                               # refresh Go BUILD.bazel files after adding, removing, or changing Go files or imports
bazel/test-inventory.sh                                            # check every tracked test file belongs to a Bazel test target
```

Run `bazel run //:gazelle` whenever a Go change adds or removes a file or changes imports:
`ci.yaml`'s `lint` job runs `bazel run //:gazelle -- -mode=diff` and `bazel/test-inventory.sh` on every run and fails on drift.
CI runs each target under `--config=ci`, which reads a test's result back from the remote cache that `.github/actions/setup-bazel` starts where a run already passed the same inputs, so a test whose inputs a change does not reach is served and not run (`.github/ci-notes/ci.md#the-remote-cache-each-bazel-job-reads`).
`--config=ci --config=audit` disables remote and disk result reads and cached test results.
CI's `bazel-shards run --audit` also synchronously cleans the same output base before each required-work invocation, clearing same-job action state without deleting fetched repositories or toolchain caches.
The driver applies its audit overrides after configuration flags; its driver and collector executables are staged outside the cleaned outputs.
A value a test reads must be the same in every kind of run, or its key differs in each and it is never served:
`.bazelrc`'s ci configuration fixes the daemon's fuzz and property counts (`LEGION_RUN_FUZZ_ITERS=2000`, `LEGION_KEPT_PROPERTY_RUNS=8`), and each service a CI job starts for its tests is at a fixed `localhost` address with a published port.
Every test target declares its non-source reads in `data` (a Bun target copies its declared files into `$TEST_TMPDIR` before running, so an undeclared read fails);
targets that cannot run sandboxed carry `tags = ["no-sandbox"]` (and `requires-network` where they pull) and still list all inputs in `data`.
A test that invokes the host `go` and inherits CI's `GOCACHE` needs `no-sandbox` when that cache is outside the sandbox's writable directories.
A test that starts Bun, Node.js or the Go command names it in its macro's `tools` list (`bazel/tools/defs.bzl`), even when it only looks the command up to decide whether to skip.
The macro adds the tool's files to `data`, and `//bazel/tools:with_tools` puts its directory first on `PATH`; the Go SDK also supplies `gofmt`.
A Bun target already holds Bun and puts both `bun` and `bunx` on its own `PATH`.
A shell or Go target that holds `"bun"` runs `bun x` rather than `bunx`, since `@bun//:bun` supplies the `bun` executable alone.
A helper's subprocesses need the same declarations as a test's own commands, including tests in suites held back from pull requests.
A target that builds or lists checkout Go packages also holds `//:go_work` and their `go_srcs` (`bazel/go/srcs.bzl`).
This includes helpers that invoke Go through `packages.Load`, `go/build`'s source importer, `cmdtest` or `testtypes`.
Use the existing source group for those roots; a test that compiles its own test package holds `go_test_srcs` instead, so its data do not depend on itself.
These groups hold each imported package's Go directory headers as well as its compilation sources and embeds.
Keep a plain-only reader's data conditional on `//bazel/go:race`, and give a part that runs no reader its own data and tool environment rather than the parent's source closure.
A configured prebuilt-binary branch needs no host-build inputs for its unexecuted fallback.
Fixture-only builds and `GOWORK=off` commands keep their own module boundaries; a workspace module-directory query needs the workspace files but no checkout package closure.
External module files that the query then opens need declared pinned-source inputs too: neither `//:go_work` nor checkout `go_srcs` supplies them.
Declare such files from the same `go_deps` repository that supplies the compiled module, not a second download or a copied fixture.
If Gazelle does not export them, `go_deps.module_override` can apply an `exports_files` patch after BUILD generation without another version or checksum.
Pass each file's `$(rlocationpath <label>)` in a target environment variable and list those variable names in `LEGION_TOOL_FILES`, so `with_tools` resolves them to absolute paths.
A target whose tools set `LEGION_TOOL_FILES` (including module-default tools when `tools` is omitted) replaces `env`'s `LEGION_TOOL_FILES`; a target with no configured host-tool reader sets `tools = []`.
Under Bazel, a missing declared path fails rather than running `go list -m` or reading the host module cache; an ordinary `go test` may keep its module-query route when the variables are absent.
A checkout target that holds `bun_checkout` keeps an existing developer `node_modules`.
Where none exists, `with-tools.sh` stages the root and every missing workspace install beside the checkout, outside both repository walks.
Under the checkout-install lock it publishes each complete workspace before the root using the compiled `//tools/cmd/rename-only` executable that `bun_checkout` declares as `LEGION_RENAME_ONLY`.
The checkout's parent must be writable.
Publication uses `os.Rename`, with no copy fallback even across bind mounts whose device numbers match.
A refused rename leaves no new destination, and failure removes only that invocation's unpublished staging.
Previously published workspaces and existing developer root or workspace installs stay untouched, so another caller can finish an interrupted installation.
`//bazel/tools:with_tools_test` declares the renamer directly, without installing into its own checkout.
Its standalone harness takes the compiled executable's absolute path in `LEGION_RENAME_ONLY`.
The separate `bazel/tools/testdata/mount-case_test.go` proof requires Linux user/mount namespaces and runs only on an authorized namespace-capable worker, not in an issue pod.
Supply absolute `CHECKOUT_OLD_SCRIPT`, `WITH_TOOLS_SCRIPT` and `LEGION_RENAME_ONLY` paths, retaining the old and repaired source hashes, then run `go test -v -run '^TestSameDeviceBindMountRenameOnly$' "$PROOF_DIR/mount-case_test.go"`.
It records the real same-device bind mount, the old script's copying publication and the repaired script's refusal with no destination.
A Bun runner target holds its own workspace's `package.json` whole when it reads that manifest's scripts.
Other manifest reads use that workspace's `package_fields` target (`bun_manifest_fields` in `bazel/bun/defs.bzl`, written by `tools/bazelci/cmd/bun-manifest-fields`).
Its files include the fields of every workspace it links, transitively.
The Bun runner and `bun_checkout` share `bazel/bun/inputs.bzl`: both add the installation's `install_fields.json`, lock, Bun version, patches, SDK tarballs, root fields and the fields of each workspace their package resolves from.
These are the deepest containing workspace and any nested workspaces owned by that Bazel package (`BUN_WORKSPACES`), including `//packages/dispatch:e2e/package_fields` for targets in `packages/dispatch`.
A filegroup for foreign importers (a package's `:srcs`) names `:package_fields`, never a whole packaging manifest.
The runner puts each `package_fields.json` in place of the `package.json` it was written from.
So a `scripts` change in one workspace's manifest leaves the action key of each Bun target of another workspace the same, and a run that reads the cache serves that target from it;
a change to a read field runs each target that installs from it.
A target that reads scripts, packaging metadata or other fields outside the projection holds that manifest whole and says why in `WHOLE_MANIFEST_READS` of `.github/scripts/ci-bazel-jobs.test.sh`.
Whole-source censuses keep their whole-tree declarations.
The guard's `lock-inputs` case checks actual installation consumers, including checkout shell targets, Go tests and report binaries, rather than only the Bun runner.
The runner's `bun-no-install` tag means that runner places no installation; a separate `bun_checkout` tool can still supply one.
A command that runs `bun pm pack` also holds `//:bun_workspace_fields`, since the pack loads every workspace the root manifest lists and refuses a missing one.
A target that reads all manifests' resolution fields holds the same group.
Only a real workspace installation or lock resolution (a frozen-install probe, an image install stage or a release build) holds `//:bun_frozen_install_inputs`, every manifest whole.
The guard identifies this tree's Dispatch installer by the source rule's required 40-hex stamp; an archive producer instead takes its archived source and pin, with no stamp or current-tree manifest requirement.
Docs and browser targets reuse the installation and retain only the particular whole manifests whose scripts they run.
Each Go file of the modules the root `go.work` uses must compile in a required CI target, including tagged and other-platform files.
From the root, `go run ./tools/bazelci/cmd/bazel-tags` prints each file that no required target compiles.
It reads `.github/ci/configurations.json`, or the file given by `-configurations`, and inventories every full merge-group configuration.
This includes suites held back from pull requests.
It also reads `.github/workflows/ci.yaml`, or the file given by `-workflow`, for the shard job's `timeout-minutes`, which strictly bounds each shard configuration's `--test_timeout` values after conversion to seconds.
It uses each configuration's target sets, build or test command, flags and runner architecture.
Configured `bazel cquery` edges supply build tags, platforms and transitions.
A wildcard-only manual target proves no coverage unless a requested target depends on it.
A configuration that names the manual target requests it, as `bazel-shards plan` does.
The host-Go constructors attach configured command metadata to their executing tests.
The `go_vet` and `host_go_harness` macros in `bazel/go/host.bzl` use the same arguments for execution and discovery.
Forced-order listing completes the real patch, replacement and checksum preparation before returning its files.
Cipher build metadata calls the constructors the owning tests use, including `backends.All()`, through a Go process inside the Envoy module.
Only a required test invocation which selects the owning test earns nested execution credit.
Building a test holder or holding a source-only provider earns none.
The transitioned `go_srcs_for_platform` rule also earns no compile credit; an embedded `go_source` is credited only to the real compiler that embeds it.
An unknown test selection or differing native-CGO repository file sets is an unresolved result, not coverage.
A file that only another build tag compiles gets a compile-only `go_test_part` target under a transition (`race = "on"`, `gotags`).
Tag it `manual` and name it in a required build configuration, such as `x86-64-build`.
`-list <file>` writes each Go file, its constraint, configuration name, compiling target and compile context, or `NONE`.
`-without <target>` omits that target's configured host-Go commands to expose files that only those commands compile.

The graph proofs in `bazel/coverage-list.py` and `.github/scripts/ci-bazel-jobs.test.sh` use the same configuration-wide manual-label rule.
The required-target inventory includes explicitly named compile-only targets, but the comparison with previously executed tests credits only configurations whose command is `test`.
Build sets with `target_tag` select only that exact Bazel target tag and earn no test ownership.
Native release links run whole in `arm64-release-builds`, and separate declared notices actions run in `arm64-release-notices`, each a dedicated shard entry.
Their platform lists and Legion linker assignments come from the existing release manifests and .github/legion-release-stamps.json; the notices checker is the pinned `//tools:go_licenses` in the execution configuration.

A file that only another platform builds gets a cross `go vet` target, as `//packages/envoy:go_vet_windows` is.
`go run ./tools/bazelci/cmd/bazel-goversions` prints each module that a shipped binary's recipe links at another version than the one Bazel builds and tests with.
It reads release archive membership from the three target JSON files through their owners:
`release-push.sh legion-targets` for Legion, `.github/go-release-targets.json` for the listener and Linux agent-secrets archives, `.github/agent-secrets-client-targets.json` for the Darwin client, and `.github/envoy-infra-targets.json` for the plugin and CLI.
Where the JSON lists architectures alone, the native `release-go platform` command supplies the same GOOS that its build mode uses.
For images it reads the publishing build's `with.platforms` and architecture matrix from `.github/workflows/release-envoy-listener.yaml` and `.github/workflows/worker-image.yaml`, ignoring load-only smoke builds.
`-list` prints each family/platform pair without listing dependencies or running Bazel.
The comparator executes `.github/scripts/release-build-legion.sh` for Legion and the Go execution owner `tools/bazelci/cmd/release-go/main.go` for the other nine families, sharing their packages, target environment and build flags with the shipped builds.
Release jobs build that standard-library-only file once with `GOWORK=off`, `CGO_ENABLED=0`, an empty `GOFLAGS`, and Go's `GOHOSTOS`/`GOHOSTARCH`, then reuse the native executable for every target.
Each image builds the same native executable in a separate `release-go` stage and bind-mounts it into its build steps; the worker also uses its `workspace-edit` command before downloading modules.
The helper can therefore run before the worker's omitted workspace modules exist, and a target's GOOS/GOARCH cannot cross-compile the helper itself.
The comparator builds the owner once in scratch for its own runtime platform, independently of inherited target variables, and compares both cgo settings for the listener, whose build leaves cgo unset.
For worker builds it copies the workspace and executes the same owner's `workspace-edit` command, then relocates the surviving paths.
The comparator covers module selection, not proof that an existing shipped binary links the wrong version.
A target that fetches at its own run time (one that runs the host `go`, starts a container image or downloads anything as it runs) is listed in `bazel/fetch/targets.json`, which gives it a marker of `@cache_fetch_drill` through its macro, so the upstream outage drill can force it to run (`bazel/fetch/repositories.bzl`).
That committed membership is needed during repository loading, before configured host-Go commands can be queried.
Host-Go constructors refuse a missing marker at loading, and `bazel-tags` derives runtime-fetch candidates from their configured metadata and checks each executing holder's own marker.
The non-host-Go runtime-fetch population stays in the same inventory.
`//tools/bazelci/fetch:fetch_test` holds the exceptions to exactly the approved eight, and `.github/ci-notes/ci-caches.md#the-bazel-input-fills` says which cache serves what each target fetches.
The native `//packages/envoy:smoke_image` and `//packages/envoy/infra/host/heldportwrapper:heldport_image` targets declare an untagged image archive and an identity JSON file containing its manifest and config digests.
Their build actions run the original Dockerfiles; their required tests check that Docker's manifest and the OCI layout describe the same image.
Each image-consuming test loads its declared archive on its own runner, once per test binary, and uses a local reference derived from the complete config digest.
The held-port build extracts the smoke archive and passes BuildKit `--build-context smoke_base=oci-layout:///<layout>@sha256:<manifest>` and `BASE=smoke_base`, so both `FROM` instructions and `COPY --from=base` consume the pinned output.
No consumer builds the smoke image or relies on a previous job's Docker daemon.
Only the `pulumilive` configuration adds the held-port archive to `host_test`; its ordinary ARM race tests retain their non-image path.
Outside Bazel, the smoke and live tests still accept the caller's explicitly built `ENVOY_SMOKE_IMAGE` and `ENVOY_SMOKE_HELD_PORT_IMAGE`.
The worker image carries Bazel:
`bazel` and `bazelisk` on its `PATH` are the bazelisk of the `bazelisk` row of `.github/ci-tools.yaml`, and its `~/.bazeliskrc` points bazelisk at `/opt/bazelisk`, which holds the Bazel `.bazelversion` pins, so bazelisk runs that version with no download.
A Bazel at another version is not there and cannot be downloaded there:
set `BAZELISK_HOME` to a directory of your own under `$TMPDIR` for it.
In a Legion pod, pass `--output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m` and `--jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048` on single targets and run `bazel shutdown` when done (`skills/legion-worker/references/tools.md`).
