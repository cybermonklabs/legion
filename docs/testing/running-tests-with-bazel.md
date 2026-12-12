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

## Optional servers for a target

The Go `go_test` macro accepts `services = ["postgres"]`, `["postgres_pg_stat"]`, `["nats"]`, `["nats_core"]` or `["seaweedfs"]`, including combinations.
The shell and Bun macros accept the same service names, with the alias and environment rules described under "Non-Go targets that own their services" below.
`bazel/go/services.bzl` maps each name to its server and the environment variables its tests read.
The macros wrap an opted-in target in a `rules_itest` `service_test`.
They wait for its health checks before the test starts and stop its servers when the target ends.

An opted-in `go_test` runs its generated `_inner` and `_run` targets only through that wrapper.
The selectors exclude those generated targets, which carry `manual`.
An empty `services` list keeps the existing rule and service route.

For service-wrapped shell and Bun targets, `bazel/coverage-list.py` follows the wrapper's declared `test` executable reference to its native runner.
It interprets the wrapper's effective arguments and the combined wrapper/executable data, while keeping native coverage under the public label, its unit and the recorded configuration.
An executable lookup does not select another target or claim that the private helper executed.
A missing executable reference or declaration fails the inventory rather than treating empty wrapper coverage as complete.

`bazel/postgres` supplies checksum-pinned PostgreSQL 18, PostgreSQL 16 and PgBouncer archives.
`bazel/seaweedfs:weed` supplies checksum-pinned SeaweedFS.
Cipher's `storetest` can read `BROKER_TEST_POSTGRES` as the runfiles path of `//bazel/postgres:bin_postgres`, with `//bazel/postgres:postgres` in `data`.
Without that variable, its own-server helper keeps the host `pg_config`/`PATH` lookup.

Envoy's `tests3` accepts `TESTS3_WEED` as the runfiles path of `//bazel/seaweedfs:weed`, with that label in `data`.
It also accepts the endpoint and supporting variables supplied by the `seaweedfs` service.
Without either opt-in, `tests3` keeps its container route.

## Declared tools and service inputs

`//bazel/tools:defs.bzl` exports `tool_attributes(names)`, returning `data` and `env` for a target.
Merge those fields into the target and activate the wrapper through the suite or runner routes below.
The wrapper is not a global setting.
The Go `go_test` and `go_test_part`, shell `harness_test` and `step_test`, and Bun `bun_test` and `bun_script_test` macros accept `tools = [...]` and merge those fields for the caller.
When `data` is omitted, a Go part with no `tools` drops only data added solely for its base target's tools and keeps caller-owned data.
A part naming tools keeps the base data.
Explicit `data` replaces inherited data, with the package's `all_files`, `//:bazel_pins` and the part's own tool data added.
Tool activation is never inherited; each part activates only the tools it names.
Service-wrapped Go bases keep the same part-data rules and service wrapper; inherited attributes come from the inner Go test, except tags from the public target.
Declaring `tools` supplies runfiles and environment metadata; a suite normally passes `--run_under=//bazel/tools:with_tools` to activate them, or a checkout harness passes `--with-declared-tools` immediately after its script.
That `bazel/sh/checkout.sh` option runs the declared `//bazel/tools:with-tools.sh` wrapper around the unchanged native command; the database-skips, callout-check and Stage 1 targets use it so the job's outer Go CPU recorder remains in place.
For a service-wrapped Bun target with tools, the macro declares that same wrapper and passes `--with-declared-tools` as the first runner option, after the Bun, install and directory arguments.
The runner consumes the option and executes the wrapper around itself with the option removed, after `svcinit` has supplied tool metadata and before the copy, `before` script or Bun command starts.
An outer `--run_under` alone cannot activate those tools because it runs before `svcinit` supplies the inner environment.

`//bazel/bun:service_tools_test` exercises this boundary with core-only NATS and real Go builds from both its `before` script and its Bun command.
Both consumers compile against the declared offline proxy, publish and receive a message through the owned server, and check a refusing ambient-host-Go control.
The test retains their compiler, proxy, module-cache and service results in `service-tools-receipts.json`.

The tool names are `bun`, `bun_checkout`, `checkout_state`, `go`, `go_workspace`, `omp_release` and `postgresql`:

- `bun` declares the binary pinned by `.bun-version` and `.github/ci-tools.yaml`.

- `bun_checkout` declares `//:bun_install_inputs`, `@bun_checkout//:install` and the shared `bazel/tools/bun-checkout.sh` helper.
  The repository rule delegates archive creation to the helper's `archive` command.
  It archives the existing frozen, script-free `@bun_deps` install with sorted members and fixed mtimes and owners; the repository rule writes its member list and SHA-256 beside it.
  After Bun installs into the private `@bun_deps` tree, its creator completes missing bin links of dependencies in a dependency cycle, peers or not, from the resolved package links and their `bin` metadata.
  It preserves existing links and refuses ambiguous providers instead of resolving dependency versions again.
  Archive creation and verification never repair the input tree.
  The wrapper delegates to the helper's `publish` command, which publishes missing dependency trees under a checkout-specific lock and verifies every installed tree against that archive before executing the test.
  Verification includes file bytes, links, extra entries and modes, except the directory setgid bit inherited from some build volumes.
  It still detects executable-bit changes and setgid changes on regular files.
  A stale or modified developer install is refused, not trusted or overwritten.
  An undeclared workspace `node_modules` is also refused.
  A workflow whose earlier steps read `node_modules` runs `bazel run //bazel/tools:publish_bun_checkout` first.
  That entry delegates to the same `publish` command for the checkout it runs from and applies the same refusal rules.

- `go` declares `//bazel/tools:go`, with the complete SDK selected by `go.work`, not only the `go` executable.
  The wrapper puts it first on `PATH` and sets its `GOROOT`.
  It also declares `//:go_work`, the workspace and module files its go reads; a target that runs it also declares its source inputs.

- `go_workspace` is the opt-in native-Go alternative to `go`.
  It declares the same complete SDK, `//:go_work`, and `@go_workspace_proxy//:proxy`.
  The repository rule copies `go.work`, `go.work.sum` and all four workspace members' `go.mod`/`go.sum` files at their relative paths, preserving local replacements.
  It runs the declared SDK's `go mod download all` with a fresh module cache and the checksum database disabled.
  Go checks ZIPs and required `go.mod` files against the committed workspace/member sums; materialization fails if Go reports a mismatch or changes any copied input, including adding a missing checksum.
  No write reaches the committed inputs.
  The proxy's actual `.info`, `.mod` and `.zip` files are declared runfiles, including unselected versions' `.mod` files needed to load the graph.
  Mutable version lists, `@latest`, sumdb state and module-cache bookkeeping are not published.
  Downloads occur only during repository materialization; no second version or URL lock table is maintained.
  Targets still declare their own source and overlay inputs.

  `with-tools.sh` resolves `LEGION_GO_WORKSPACE_PROXY` from the proxy's `ROOT` runfile to its directory through `LEGION_TOOL_DIRS`.
  The wrapper selects only that `file://` proxy, sets `GOTOOLCHAIN=local`, `GOENV=off` and `GOSUMDB=off`, and clears private/direct-proxy exemptions.
  Each invocation gets a fresh writable `GOMODCACHE` and `GOPATH` under `TEST_TMPDIR`, outside the real checkout.
  An existing writable `GOCACHE` remains a derived action cache; otherwise the wrapper gives it a directory under the same temporary root.
  The wrapper leaves overlay flags and caller `GOFLAGS` intact and lets Go discover the command's own workspace, including a copied checkout or worktree.
  Missing modules fail against the file proxy without network or direct fallback.
  The existing `go` tool does not enable this policy.

  `bazel test //bazel/tools:go_workspace_proxy_test` exercises real checksum failures, unchanged source inputs, deterministic proxy publication, native offline list/build/test commands and an absent-module network-fallback control with a tiny local proxy.
  It does not fetch the repository's full module closure.

- `checkout_state` declares `//tools/bazelci/cmd/runtime-inputs:runtime-inputs` as `LEGION_CHECKOUT_STATE_TOOL`.
  From a local checkout, build and locate that Go program with Bazel's selected SDK, then export its computed identity before running a checkout-reading target:

  ```sh
  env -u ACTIONS_ID_TOKEN_REQUEST_TOKEN -u ACTIONS_ID_TOKEN_REQUEST_URL bazel build //tools/bazelci/cmd/runtime-inputs
  runtime_inputs=$(env -u ACTIONS_ID_TOKEN_REQUEST_TOKEN -u ACTIONS_ID_TOKEN_REQUEST_URL bazel cquery --output=files //tools/bazelci/cmd/runtime-inputs)
  execution_root=$(env -u ACTIONS_ID_TOKEN_REQUEST_TOKEN -u ACTIONS_ID_TOKEN_REQUEST_URL bazel info execution_root)
  export "$("$execution_root/$runtime_inputs" checkout --root "$PWD")"
  ```

  In CI, setup installs the same built program at `$RUNNER_TEMP/legion-runtime-inputs/runtime-inputs`; run `export "$("$RUNNER_TEMP/legion-runtime-inputs/runtime-inputs" checkout --root "$PWD")"`, or set the setup action's opt-in `export-checkout-state: 'true'` to export it through `GITHUB_ENV`.
  Setup produces and validates identities only in cache-enabled build/test jobs; its preserved query-only and installation-check skips produce none, even when `require-tools` or `export-checkout-state` is set.
  Only targets whose `env_inherit` names `LEGION_CHECKOUT_STATE` consume that identity; it is not a global test environment setting or part of `LEGION_RUNNER_TOOLS`.
  The identity uses the writer's canonical encoding for actual HEAD, symbolic ref, available history and shallow boundary, semantic index entries, status, tracked diff, nonignored untracked bytes and applicable jj provenance.
  Index stat-cache refreshes and ignored-file bytes are excluded; they do not change the provenance checks' answers.
  `with-tools.sh` recomputes these facts before the native command and refuses a missing or stale identity rather than substituting a new one after Bazel has keyed the test.
  The database-skips and Stage 1 targets declare this tool and inherit the carrier.

- `omp_release` declares the original release archive retained by `.github/actions/install-omp` with `retain-archive: 'true'` or `archive-only: 'true'`.
  Both modes export `LEGION_OMP_RELEASE_ARCHIVE`.
  Archive-only mode verifies and retains the archive without unpacking, installing or executing OMP, so graph-only callers can run on arm64.
  Default installer users still discard the archive.
  `@omp_release` copies those local bytes without downloading, extracting or repacking them, checks their SHA-256 against the worker Dockerfile and reads the release layout from `.omp-pin`.
  A missing archive or a digest mismatch fails repository materialization before native tests.
  `with_tools` supplies its declared release directory as a percent-encoded `SKILL_SCENARIOS_OMP_RELEASES=file://…` URI, including spaces, reserved characters and non-ASCII path bytes.
  The rig still verifies the selected OMP binary against the original archive through that existing seam.
  Native developer runs without this tool keep their existing release source and installer behavior.

- `postgresql` declares the locked PostgreSQL 18 clients and matching libpq, including all unpacked package files and executable wrappers.
  `PGBIN` and `PATH` select those clients ahead of a runner's older installation.
  Their system-library prerequisite is Ubuntu 24.04 on Linux x86_64 or arm64; the repository resolves those clients' actual library closure, watches the resolved files, and declares their byte digests in `host-runtime.json`.

The wrapper resolves `LEGION_TOOL_PATH`, `LEGION_TOOL_FILES` and `LEGION_TOOL_DIRS` as runfiles before it executes the test.
Tool declaration alone does not install or start a service.
The CI configuration accepts `LEGION_RUNNER_TOOLS`, `LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS` as test inputs.
`setup-bazel` writes the runner identity with the one Go runtime-input writer.
The configured `bazel-test` action has no named-service identity inputs; forwarding prepared service identities through it remains pending.
Direct callers can use the same Go writer for service identities.
Service connection addresses remain ordinary connection settings, never proof that a job-owned service belongs to a target.

`LEGION_RUNNER_TOOLS` also covers native shell utilities (including `env`, `id`, `timeout`, `realpath`, `cat` and `tail`), `jj`, Node, tmux, the `LEGION_TEST_OMP` executable and dedicated install payload, Python and libpq, and stable Docker engine settings including its build commit.
The runner inventory includes shell pipeline producers such as `yes`, which Pi Envoy's typed-shell suite runs for real endless output.
CI-results' `placeholderOf` runs the actual `printenv` command to read `DISPATCH_RESULTS_TOKEN`.
The selected executable's bytes and its loader-resolved library bytes enter the same Runner identity.
Python payloads include the selected interpreter's complete stdlib and extension trees plus the optional PyYAML package tree; the stdlib walk excludes site-package trees and derived bytecode caches.
Native C inputs include compiler-selected helpers, startup objects, linker-script dependencies and ordered system header search payloads, including precompiled headers.
Each header entry retains the compiler-reported root's order and spelling separately from its fully resolved directory.
Header traversal follows ordinary file and directory links across include-root boundaries and records each link's logical path, text and resolved target alongside the reachable file-byte digests.
Dangling links retain their text without invented target bytes; broad roots or targets, active-ancestor cycles, unreadable or unsupported inputs, and walks exceeding 131,072 visited entries or 2,147,483,648 file bytes fail with the offending path.
Entries count directories, links and files; repeated aliases retain their provenance and count toward the bounds.
Compiler banners, temporary object names and derived `.cache`, `__pycache__`, `.pyc` and `.pyo` entries are excluded.
Runtime probes and Docker inspection commands have a 10-second timeout; an unavailable or timed-out optional daemon remains absent.
Missing optional tools or an unreachable Docker daemon are recorded as absent; a set but invalid `LEGION_TEST_OMP` is an error.
The optional `setup-bazel` input `require-tools` takes space-separated tool names, including `omp`, `python`, `libpq` and `docker_daemon`, and fails before tests if any is unavailable (`runtime-inputs runner --require <name>` is repeatable).
For a target-owned container, `runtime-inputs services --docker-images-json '{"judge":"example/judge@sha256:<64 lowercase hex digits>"}'` inspects the pinned platform image and hashes its configuration defaults.
Combine it with `--settings-json '{"judge":{"cpus":"2","memory":"4g","read_only":true}}'` to include run settings under the same logical name; supply no credentials or connection addresses.
The configured action does not accept `docker-images` or service-settings inputs.
Shared named-service identity wiring and scheduled cache-enabled/fresh comparisons await the shared tool's published interface.

The Go, shell and Bun test macros accept the per-target `cacheable` opt-out of automatic `external` tagging.
No target currently uses that opt-out.
A later opt-out requires both target-owned service lifecycle from declared inputs and a matching scheduled comparison for the target's current configuration.
An explicit `external` tag supplied on that target still wins; a part's opt-out is its own and is not inherited from the base target.

## Non-Go targets that own their services

The shell `harness_test` and `step_test` macros and Bun `bun_test` and `bun_script_test` macros accept `services = [...]` and `service_aliases = {}`.
An owning target starts the declared services, waits for their health checks, and stops them after its test.
The service names and their default environment variables are defined in `bazel/go/services.bzl`:

- `postgres` provides `BROKER_TEST_DATABASE_URL`, `DISPATCH_TEST_DATABASE_URL` and `LEGION_TEST_PG_DSN`.

- `postgres_pg_stat` provides `DISPATCH_PG_STAT_DATABASE_URL`.

- `nats` provides `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL` for a JetStream server.

- `nats_core` provides the same two variable names for a core-only server.

- `seaweedfs` provides the `TESTS3_*` coordinates, log and executable path used by the file-store tests.

Services run from declared inputs with state under the test's temporary directory.
Service composition preserves caller tags, including `no-sandbox`, `requires-network`, `local`, `exclusive`, `cpu:4` and `external`.
The existing automatic `external` tagging still applies, and a Bun target with `install = False` keeps `bun-no-install`.
These interfaces let targets opt into ownership; their availability does not mean every target has migrated off job services.

`//scripts/sessions:bun_test`, `//packages/envoy/scripts:database_skips_test`, `//packages/envoy/scripts:callout_check_stack_test` and `//scripts:stage1_skeleton_test` own PostgreSQL through this interface.
Sessions keeps its no-install Bun selection and non-C collation.
Database-skips maps both native database variables to one server and keeps its real overlays and checkout/worktree controls.
Callout-check retains its own authenticated NATS stack and receives eight declared Bazel-built executables through `dev-stack.sh --binaries`.
Its launcher also passes `--nats-claim-dir "$TEST_TMPDIR/callout-claims"` through `callout-check.sh` to `dev-stack.sh`, which gives natsd `-claim-dir` with that path.
The target owns this private registry; the stack retains its `-claim-for` claim across restarts and removes only records naming its own PID after its final NATS process stops, including a forced stop.
It leaves the directory and any other process's claims intact for their owner to remove.
With no `--nats-claim-dir`, native developer runs keep the shared `/tmp/legion-loopback-hosts-<uid>` registry and its restart exclusion; their claims remain for a later run to sweep after the owning script exits.
The option does not relocate the stack's `WORK_DIR`, whose Unix sockets still use its existing short-path temporary directory.
Stage 1 receives its password-authenticated TCP URL through `{"LEGION_E2E_PG_DSN": "postgres"}` and still builds and checks the actual checkout.

The Dispatch-stack targets in `packages/envoy-client/BUILD.bazel` (`bun_test_ci_results`, `bun_test_ci_report` and the generated `bun_test_<lane>` rows) each own PostgreSQL and export only `DISPATCH_TEST_DATABASE_URL`.
Their native helpers still create and drop their own databases, stop their Dispatch and broker processes, and build the real Go commands from each target's source inputs.
Each target declares `go_workspace`; its service-wrapped Bun runner activates `//bazel/tools:with-tools.sh` after receiving tool metadata, so the `before` script and every native Go build inherit the declared SDK and offline workspace proxy.
Caller Go flags are target-scoped inputs: declare `env_inherit = ["GOFLAGS"]` only on targets that consume them.
Do not set a global `--test_env=GOFLAGS` for unrelated tests.

Owned PostgreSQL defaults to `pg_textsearch.compress_segments=off`.
PostgreSQL readiness reads `server_encoding`, the database's collation and ctype, `max_connections`, `shared_preload_libraries`, `pg_textsearch.compress_segments`, ICU collation availability, and the available `vector` and `pg_textsearch` extension versions.
A mismatch fails readiness on every check, even after the first healthy result.
The connection ceiling, preloads and compression setting are compared with PostgreSQL's own parsing of the effective launch options, so later `-c` arguments retain precedence.
Compression overrides use PostgreSQL's native boolean parser, so accepted aliases are compared by value rather than spelling.

PostgreSQL and NATS wrappers retain `services-start.jsonl` timing rows and append `launch`, `healthy` and final `stop` rows to `services-lifecycle.jsonl`.
Each lifecycle row includes the owning label, executable path and SHA-256, PID and kernel start ticks, incarnation, endpoint, state root and readiness.
Healthy PostgreSQL rows also hold the settings readback; wrapper stop rows hold child and wrapper exit codes.
The shell wrappers reuse `scripts/e2e/lib/process-tree.sh` for identity checks and bounded shutdown, with ten seconds for the child and two seconds for the wrapper's final receipt.
In a Bazel test context on Linux, the callout stack writes the same lifecycle evidence for each of its NATS incarnations and retains its existing authentication, log-reported endpoints and restart behavior.
Receipts stay under `TEST_UNDECLARED_OUTPUTS_DIR`, or `TEST_TMPDIR` when undeclared outputs are unavailable.

### Aliases replace a service's default exports

`service_aliases` maps each destination environment variable to a service named in `services`.
For example, `{"DATABASE_URL": "postgres"}` gives the test its owned PostgreSQL URL as `DATABASE_URL`.
Once a service has any alias, it exports only its explicitly listed destinations, not its default variables.
To retain the standard PostgreSQL variables as well as two aliases, list every desired destination:

```starlark
services = ["postgres"]
service_aliases = {
    "BROKER_TEST_DATABASE_URL": "postgres",
    "DISPATCH_TEST_DATABASE_URL": "postgres",
    "LEGION_TEST_PG_DSN": "postgres",
    "DATABASE_URL": "postgres",
    "LEGION_E2E_PG_DSN": "postgres",
}
```

Aliases select a single URL from `postgres`, `postgres_pg_stat`, `nats` or `nats_core`; SeaweedFS has no single URL to alias.
The alias mapping does not change the service table or the environment Go callers receive.
An unknown service, an alias of a service absent from `services`, or two services exporting the same variable is refused.

A target that needs core NATS for its normal tests and a separate JetStream NATS/PostgreSQL pair for skill scenarios can use these attribute values:

```starlark
services = ["nats_core", "nats", "postgres"]
service_aliases = {
    "DISPATCH_TEST_DATABASE_URL": "postgres",
    "SKILL_SCENARIOS_NATS_URL": "nats",
    "SKILL_SCENARIOS_POSTGRES_URL": "postgres",
}
```

Here `nats_core` has no aliases, so it keeps `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`.
The JetStream server exports only `SKILL_SCENARIOS_NATS_URL`, and PostgreSQL exports both `SKILL_SCENARIOS_POSTGRES_URL` and `DISPATCH_TEST_DATABASE_URL`.
No canonical NATS variable is shared by the two servers.
`//packages/pi-legion:bun_test` uses this three-server topology.
Its `LEGION_TEST_SKILL_SCENARIOS_SERVICES=declared` fixture mode selects the nonempty dedicated pair together before evaluation of native cases and uses its PostgreSQL URL for database cleanup.
The target also declares `LEGION_E2E_DISPATCH_STACK=1`, so controller-start-omp.test.ts's real Dispatch/open-records cases run on that same owned PostgreSQL server rather than a workflow service or ambient URL.
A partially configured dedicated pair fails instead of mixing in the core server or falling back to Docker.
Outside that dedicated mode, native developer runs retain their complete `LEGION_TEST_*` pair or the rig's own service containers.
The OMP suites keep core-only NATS, including their real JetStream probe and its two intentional skips.
The main lane's service-wrapped Bun runner activates `go_workspace`, `postgresql` and `omp_release` before Bun imports; selected-checkout, label and overlay builds remain real Go commands.
The existing `pi-legion/pi-legion` job preloads the real Docker judge image and prepares image/settings JSON; the configured action does not yet consume those outputs.
Its preparation script reads `rig.sh judge-inputs`, whose argument templates use the same builder as real judge execution and identify generated paths, prompt/key contents, connection coordinates and row parameters as runtime-input roles.
Main and score run once through the configured catalog; scheduled daily comparison registration remains pending.
Score starts no server and keeps its 1,000,000-ms guard.

Before an owning non-Go target's runner starts, the wrapper sets known unowned job-service variables to empty strings unless the caller explicitly sets those unowned variables in `env`.
Caller `env` cannot replace a service-owned variable, including an alias or a default variable that aliases replaced.
`env_inherit` cannot override an owned or scrubbed service variable.
The shared wrapper puts caller, service and declared-tool environment variables only on the public target; `$(rlocationpath)` values resolve against its declared `data`.
Bun `before` scripts pass unchanged when `service_test` owns the environment.
Without services, `sh_test` expands Make variables, so the Bun macro doubles script dollars for that expansion.

Service ownership and tool activation are separate.
For example, `services = ["postgres"]` starts a server, while `tools = ["postgresql"]` declares the client programs a test may run.
A service-wrapped Bun target with tools activates `with-tools.sh` in its inner runner; a checkout harness uses `checkout.sh --with-declared-tools`, and other suites pass:

```sh
bazel test --run_under=//bazel/tools:with_tools //path/to/package:test_target
```

### Native NATS fixtures

`//packages/pi-envoy:bun_test` owns core-only NATS for the unchanged OMP suites through `services = ["nats_core"]`.
Its authenticated reply-grant fixture remains a separate JetStream server with its own users, configuration, claimed loopback address and state.
The shared `packages/envoy-client/test/nats-server.ts` fixture starts the declared `//packages/envoy/internal/testnats/cmd/natsd` executable rather than a container.
Pi Envoy, Envoy Client and Claude Envoy's main Bun targets bind that binary as `LEGION_TEST_NATSD` and the existing `process-tree.sh` as `LEGION_TEST_PROCESS_TREE`, both with `$(rlocationpath)` and matching `data`.
The fixture resolves these paths at startup, not while importing skipped suites.
A native developer run supplies an absolute `LEGION_TEST_NATSD`; it downloads nothing and has no Docker or ambient-service fallback.
On Linux under Bazel, the fixture records its own child's PID and start ticks before exec, then appends native readiness and final reaped-exit receipts to the existing `services-lifecycle.jsonl`; its native log survives state cleanup beside those receipts.
`LEGION_TEST_NATS_OWNER` records the public target label even through service wrapping.
Startup, client reads and removal use the budgets documented in `nats-server.ts`.

### Standalone NATS fixture modes and claims

`//packages/envoy/internal/testnats/cmd/natsd` runs the standalone test server.
JetStream remains enabled by default, and `-store_dir` selects its persistent store as before.
`-core-only` disables JetStream while retaining core NATS publish/subscribe.
Combining `-core-only` with `-callout-keys` is refused.
The services `//bazel/nats:server` and `//bazel/nats:server_core` select the default and core-only modes, respectively.

`-claim-dir <directory>` selects the directory used to claim and release an automatically chosen loopback address when `-a` is absent.
On Linux, the directory must be owned by the current user with mode `0700`; the fixture creates it with that mode if it does not exist.
An empty or omitted `-claim-dir` keeps the existing `testport.ClaimDir()` default.
Claims owned by the fixture's process are released on normal shutdown.
An explicit `-a` still uses the caller's loopback address without claiming it.
