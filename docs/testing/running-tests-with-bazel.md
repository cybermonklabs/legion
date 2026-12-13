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
With declared tools, `_run` activates the shared executor without another target between the service wrapper and the Go archive that `go_srcs` reads.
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

The PostgreSQL server trees require the archive-backed Ubuntu 24.04 locale layout on Linux x86_64 or arm64, with `en_US.utf8` installed.
Their `host-locale.json` records SHA-256 digests of the whole `/usr/lib/locale/locale-archive`, `/usr/lib/locale/C.utf8/LC_CTYPE` and `/usr/lib/<host-multiarch>/gconv/gconv-modules.cache` files.
The repository rule watches each path and its resolved target, and includes the manifest in every PostgreSQL 18 and PostgreSQL 16 `:tree`.
The rule also watches the absent `/usr/lib/locale/C.UTF-8/LC_CTYPE` path.
If that file appears, materialization fails because it can take precedence over `C.utf8/LC_CTYPE`.
Both PostgreSQL services take that tree through their launcher and readiness runfiles; a test that starts its own archive server also takes the corresponding tree in `data`.
Changed file bytes change that declared input without changing the server's `initdb --locale=en_US.utf8` or libc collation semantics.
No locale directory is walked, and a separate unread locale file is not part of the manifest.
A missing required file or a hashing failure stops repository materialization rather than producing an empty declaration.
Other layouts, including per-category `en_US.utf8` data instead of the archive or custom `LOCPATH` or `GCONV_PATH` lookups, are outside this runner contract.
This declares the observed locale inputs, not a complete host runtime closure.

Envoy's `tests3` accepts `TESTS3_WEED` as the runfiles path of `//bazel/seaweedfs:weed`, with that label in `data`.
It also accepts the endpoint and supporting variables supplied by the `seaweedfs` service.
Without either opt-in, `tests3` keeps its container route.

## Declared tools and service inputs

`with_tools_test(name, test, tools)` in `//bazel/tools:defs.bzl` makes an `sh_test` that resolves the named tools and execs the wrapped test with the public target's arguments.
Its runfiles include the wrapped test, caller `data` and `tool_attributes(names).data`.
The Go `go_test` and `go_test_part`, shell `harness_test` and `step_test`, and Bun `bun_test` and `bun_script_test` macros accept `tools = [...]` and compose this executor for the caller.
No `--run_under` tool flag is needed; a job's existing CPU recorder remains outside the target.
The public wrapper carries `args`, `env`, `env_inherit`, tags, size, timeout, flakiness and shard count.
The inner Go test retains its source, caller data and run attributes, with `manual` as its only tag when it has no services.
The executor sets `GO_TEST_RUN_FROM_BAZEL=1` for Go binaries so their working directory remains the package's runfiles directory.
A Go part reads inherited attributes from that inner test and tags from the public target, except `daily-compare`, which each part declares itself.
Omitted `data` inherits caller-owned base data; explicit `data` replaces it, with the package's `all_files` and `//:bazel_pins` added.
Tools belong to the wrapper, not the base Go declaration, so each part activates only the tools it names.
Service-owning targets start their services first, then run the same tool executor before the native command.

For a service-wrapped Bun target, `svcinit` launches the shared tool executor after supplying the service environment.
The executor activates the declared tools before `runner.sh` copies inputs, runs `before`, or starts Bun, so imports and native subprocesses receive the same declared tools.
No second activation path in the Bun runner is needed.

`//bazel/bun:service_tools_test` builds real Go clients from its `before` script and its Bun command.
Both compile against the declared offline proxy and publish and receive a message through owned core-only NATS, with a refusing ambient-host-Go control.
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
  On an archive mismatch, the same helper compares a second canonical stream with the declared archive and reports the first differing entry's relative path, type, mode, size and content or link-target SHA-256.
  It prints no file contents or link targets and examines at most 65,536 member pairs or 1 GiB of payload; exceeding either diagnostic bound still refuses the original mismatch.
  `//bazel/tools:bun_checkout_test` exercises publication and real byte, type, link, mode, extra-entry and undeclared-workspace refusals without changing existing installs.
  A workflow can run `bazel run --config=ci //bazel/tools:publish_bun_checkout` to publish or verify the checkout before later steps consume the declared install.
  That entry delegates to the same `publish` command for the checkout it runs from and applies the same refusal rules.
  `setup-bazel` offers `publish-bun-checkout: 'true'` to run that entry after cache restores and before its one runner identity computation, even without a remote cache.
  The input defaults to `'false'`; `restore-cache: 'false'` skips publication even when requested.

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

  The shared executor resolves `LEGION_GO_WORKSPACE_PROXY` from the proxy's `ROOT` runfile to its directory through `LEGION_TOOL_DIRS`.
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
  The shared executor supplies its declared release directory as a percent-encoded `SKILL_SCENARIOS_OMP_RELEASES=file://…` URI, including spaces, reserved characters and non-ASCII path bytes.
  The rig still verifies the selected OMP binary against the original archive through that existing seam.
  Native developer runs without this tool keep their existing release source and installer behavior.

- `postgresql` declares the locked PostgreSQL 18 clients and matching libpq, including all unpacked package files and executable wrappers.
  `PGBIN` and `PATH` select those clients ahead of a runner's older installation.
  Their system-library prerequisite is Ubuntu 24.04 on Linux x86_64 or arm64; the repository resolves those clients' actual library closure, watches the resolved files, and declares their byte digests in `host-runtime.json`.

The wrapper resolves `LEGION_TOOL_PATH`, `LEGION_TOOL_FILES` and `LEGION_TOOL_DIRS` as runfiles before it executes the test.
Tool declaration alone does not install or start a service.
The CI configuration accepts `LEGION_RUNNER_TOOLS`, `LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS` as test inputs.
In jobs using the remote cache or explicitly requesting runtime preparation, `setup-bazel` writes the runner identity with the one Go runtime-input writer.
The configured `bazel-test` action has no named-service identity inputs; forwarding prepared service identities through it remains pending.
Direct callers can use the same Go writer for service identities, either as assignments or with `services --bazelrc <absolute-path>`.
The latter writes `test:ci --test_env=NAME=value` lines atomically; pass the file with `bazel --bazelrc=<absolute-path> test --config=ci`.
An `env_inherit` value would override that file, so the API targets inherit only `LEGION_RUNNER_TOOLS`, not either service key.
Service connection addresses remain ordinary connection settings, never proof that a job-owned service belongs to a target.

`LEGION_RUNNER_TOOLS` also covers native shell utilities (including `env`, `id`, `timeout`, `realpath`, `cat` and `tail`), Bun, `jj`, Node, tmux, the `LEGION_TEST_OMP` executable and dedicated install payload, Python and libpq, and stable Docker engine settings including its build commit.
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

The additional `browser_runtime` requirement opts the same runner computation into the host inputs of `docs/site/media/shots.ts`.
It is selected only by `runner --require browser_runtime`, or the existing `require-tools: browser_runtime` setup input; without that requirement, the field is omitted and the existing identity is unchanged.
The installed Playwright registry chooses the screenshot executable and its dedicated payload directory, including the normal HOME/XDG default, relative `PLAYWRIGHT_BROWSERS_PATH`, and its `0` mode.
No browser is launched, installed or relocated while computing the identity.
The declaration holds every payload file, executable modes, loader-resolved library bytes, and current loader candidates for the native browser's additional PCI, Wayland, XCB shared-memory and VA library families.
The captured VA accesses were negative lookups only; a missing VA library remains absent, while a newly resolvable candidate contributes its bytes.
Font families and local aliases come from the dashboard stylesheet, the editor stylesheet and their CSS imports, including Tailwind's defaults.
Fontconfig inspection records its configuration list, font catalog and ordered family fallback results, together with configuration includes, font directories, existing cache bytes and every resolved font file.
The inspection programs and their library bytes are inputs too.
The locale closure includes the native locale directories and archive, alias files, encoding-conversion configuration/modules, and explicit `LOCPATH` or `GCONV_PATH` roots.
Timezone inputs include the selected zone or POSIX-rule file, local-time aliases and timezone lookup tables.
Lookup environment values retain their original spelling and distinguish unset from empty; no locale, timezone or font setting is changed by the writer.
The browser closure follows file and directory links with their text and resolved targets, and refuses missing required inputs, broad roots, cycles, unsupported inputs or unreadable files.
Across the complete declaration it refuses more than 8,192 visited entries or 1,073,741,824 file bytes, with a separate 1,048,576-byte limit on each discovery response and configuration parse.
The successful native capture consumed 226 distinct paths; the captured hashed classes, excluding the separate static-only library class, totalled 312,660,242 bytes.
The entry limit rounds up 32 times that path count, and the byte limit rounds up twice that byte count, to allow the conservative discovered closure without an unbounded host scan.
These measurements choose refusal bounds, not a completeness claim: observer accesses, static library inspection and successful native reads are separate evidence.
The declaration grants no cache eligibility; real native archive verification, browser-read capture and screenshot comparison still gate the docs migration.

For a target-owned container, `runtime-inputs services --docker-images-json '{"judge":"example/judge@sha256:<64 lowercase hex digits>"}'` inspects the pinned platform image and hashes its configuration defaults.
Combine it with `--settings-json '{"judge":{"cpus":"2","memory":"4g","read_only":true}}'` to include run settings under the same logical name; supply no credentials or connection addresses.
The configured action does not accept `docker-images` or service-settings inputs.
The shared writer and two-BEP comparator are available; configured named-service wiring and scheduled comparison registration remain pending.

The seven non-shard Dispatch browser labels use `runtime-inputs browser --profile <name>`.
Their existing direct-call helper prepares actual Dispatch/issuer/dashboard/previous/optional-retention inputs, native PostgreSQL phase metadata and the selected browser/native payloads through the same Go collector.
Explicit prepared-path mode remains available; `--discover-runtime` reads the installed Playwright registry with the current project configuration and reuses the existing bounded loader/font/locale/timezone primitives.
Firefox's preload manifest and each WebKit wrapper's ordered library path select separate loader contexts, so a shared ELF cannot reuse another browser process's colliding library resolution.
The Docs capture's positive PCI, Wayland and XCB requirements apply only to Docs.
Prepared profiles retain those candidates and their negative lookup records without requiring libraries observed only in the Docs workload; explicit preloads and resolved ELF dependencies remain required.
The four alone profiles keep the unchanged image's PostgreSQL 18 binaries and producer-selected `pg_config` support trees.
Multiprocess, embedder and ask-card keep the native digest-pinned Docker provider, image defaults, Unix sockets and stall semantics.
These targets use the shared Bun checkout publisher and tool executor and retain their reports through the existing BEP restorer.
The report restorer requires local file references in the BEP, so direct and configured invocations disable JSON path conversion while keeping remote caching and complete output downloads.
Ask-card's configured catalog entry now executes its sole public Bazel label; its empty-plan reusable-workflow route runs the same label directly.
The configured action still does not consume prepared image/settings JSON, and the existing Chromium screenshot capture does not prove Firefox/WebKit dynamic-module completeness.
Configured transport, per-selection native reads and scheduled-pair evidence remain separate prerequisites.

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
Callout-check retains its own authenticated NATS stack and receives nine declared Bazel-built executables through `dev-stack.sh --binaries`.
`fixturebuckets` provisions an unauthenticated bootstrap incarnation before authenticated NATS starts on the same persistent store.
Both incarnations retain lifecycle receipts and the same claim-directory rules.
Its launcher also passes `--nats-claim-dir "$TEST_TMPDIR/callout-claims"` through `callout-check.sh` to `dev-stack.sh`, which gives natsd `-claim-dir` with that path.
The target owns this private registry; the stack retains its `-claim-for` claim across restarts and removes only records naming its own PID after its final NATS process stops, including a forced stop.
It leaves the directory and any other process's claims intact for their owner to remove.
With no `--nats-claim-dir`, native developer runs keep the shared `/tmp/legion-loopback-hosts-<uid>` registry and its restart exclusion; their claims remain for a later run to sweep after the owning script exits.
The option does not relocate the stack's `WORK_DIR`, whose Unix sockets still use its existing short-path temporary directory.
Stage 1 receives its password-authenticated TCP URL through `{"LEGION_E2E_PG_DSN": "postgres"}` and still builds and checks the actual checkout.

`//docs/site:build` owns PostgreSQL as `DATABASE_URL` before the screenshot harness imports its e2e helpers.
Uploads stay in PostgreSQL; this target starts no file-store service.
Its `bun`, `bun_checkout`, `go_workspace` and `postgresql` declarations activate the shared tool executor through `step_test` for both the configured `docs/site` unit and the docs-pages direct invocation.
Neither caller needs a `--run_under` tool flag or a job-supplied database URL.
The dashboard build, every screenshot, native reference-generator builds, site validation and license-notice generation retain their existing commands.
The reusable `.github/workflows/docs-site.yaml` selects `publish-bun-checkout` and `require-tools: browser_runtime` only when the site runs: CI's configured `docs/site` unit or the docs-pages direct invocation.
Both callers use this sequence:

1. Keep the native `bun install --frozen-lockfile --ignore-scripts`.

2. Keep `bunx playwright install chromium` in `docs/site`, under the runner's unchanged `HOME` and browser root.

3. Call `setup-bazel` once to restore caches, run `bazel run --config=ci //bazel/tools:publish_bun_checkout`, then build the existing Go writer and compute the runner identity once with `--require browser_runtime`.

4. Run the selected site target through `bazel-test`, or run the docs-pages command `bazel test --config=ci --test_env=HOME //docs/site:typecheck //docs/site:build`.

A typecheck-only `docs/docs` selection still skips native Bun and Playwright setup, requests no checkout publication and leaves `require-tools` empty.
Every other setup caller keeps the default of no checkout publication; browser discovery is absent unless explicitly required.
The shared checkout publisher verifies existing dependency trees against the declared archive; it does not repair or overwrite a differing native install.
Before either docs caller relies on this sequence, that publisher must verify the unmodified native install on a real runner.
A mismatch blocks activation rather than permitting a repaired install or weaker verification.
This source wiring and the `browser_runtime` fixture checks do not establish native archive equality, complete native browser-read coverage or screenshot equivalence.

The migrated Dispatch-stack targets in `packages/envoy-client/BUILD.bazel` each own PostgreSQL and export only `DISPATCH_TEST_DATABASE_URL`.
Their native helpers still create and drop their own databases, stop their Dispatch and broker processes, and build the real Go commands from each target's source inputs.
Each target declares `go_workspace`; the shared executor runs after service setup and before the Bun runner, so the `before` script, imports and native Go builds receive the declared SDK and offline workspace proxy.
Caller Go flags are target-scoped inputs: only these ten migrated targets declare `env_inherit = ["GOFLAGS"]` in the session-stall population.
They receive the job's `GOFLAGS=-trimpath`; the other stall targets do not inherit it.
Do not set a global `--test_env=GOFLAGS` for unrelated tests.
`//packages/envoy-client:bun_test_followers` and `//packages/envoy/scripts:count_filters` are not migrated: they keep host Go and the session-stall job's PostgreSQL URL without inheriting `GOFLAGS`.
That job retains its PostgreSQL service, settings readback and connection-ceiling check for both consumers.
Before the suites run, it prebuilds untrimmed `./cmd/dispatch` together with `./internal/testnats/cmd/calloutd`, separately from the seven-command trimmed prebuild, so the native consumers do not rely on the trimmed Dispatch closure.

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
The public service wrapper owns caller and service environment variables and merges the tool executable's `RunEnvironmentInfo` once.
Caller `$(rlocationpath)` values resolve against the public wrapper's declared `data`; the tool executable supplies its own runfiles and environment.
Bun `before` scripts pass unchanged when `service_test` owns the environment.
Without services, `sh_test` expands Make variables, so the Bun macro doubles script dollars for that expansion.

Service ownership and tool activation are separate.
For example, `services = ["postgres"]` starts a server, while `tools = ["postgresql"]` declares the client programs a test may run.
Declaring those tools activates the shared executor automatically.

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
`-envoy-stream` provisions `ENVOY_NOTIFICATIONS` before it prints the provisioning-ready line.
It cannot be combined with `-core-only` or `-callout-keys`.
The services `//bazel/nats:server` and `//bazel/nats:server_core` select the default and core-only modes, respectively.

`-claim-dir <directory>` selects the directory used to claim and release an automatically chosen loopback address when `-a` is absent.
On Linux, the directory must be owned by the current user with mode `0700`; the fixture creates it with that mode if it does not exist.
An empty or omitted `-claim-dir` keeps the existing `testport.ClaimDir()` default.
Claims owned by the fixture's process are released on normal shutdown.
An explicit `-a` still uses the caller's loopback address without claiming it.
