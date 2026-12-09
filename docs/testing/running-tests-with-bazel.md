# Running tests with Bazel

Every modelled Go test, Bun suite, and shell or Python harness has a Bazel target in the `BUILD.bazel` beside its code, and CI selects and runs them through Bazel alongside plain `go test` and `bun test`:

```sh
bazel test //packages/daemon/internal/api:api_test                 # one Go test target
bazel test --config=ci --config=race //packages/envoy/internal/bus:bus_test  # under the race detector (also --config=e2e, memory, multiprocess, natslive, pulumilive, serverchange, smoke, twobuild)
bazel test //packages/contracts:bun_test //packages/contracts:typecheck  # Bun tests and package scripts
bazel test //.github/scripts:check_workflow_files_test             # one shell harness
bazel run //:gazelle                                               # refresh Go BUILD.bazel files after adding, removing, or changing Go files or imports
bazel/affected.sh origin/main HEAD                                 # test targets bazel-diff reaches from base to head (hashes both commits, stores nothing between runs)
bazel/test-inventory.sh                                            # check every tracked test file belongs to a Bazel test target
bash bazel/services-inventory.sh                                    # check server ownership, retained clients, URL routes and exceptions against the real graph
```

Run `bazel run //:gazelle` whenever a Go change adds or removes a file or changes imports:
`ci.yaml`'s `lint` job runs `bazel run //:gazelle -- -mode=diff`, `bazel/test-inventory.sh` and the real `bazel/services-inventory.sh` on every non-draft run and fails on drift.

`//BUILD.bazel`'s `gazelle:build_tags` list makes Gazelle include tagged Go files in their targets' `srcs`; it does not enable those tags when compiling a target.
`rules_go` still applies each file's `//go:build` constraints.
The list includes `natsv2_10_29` so the two version-only bus tests belong to `bus_test`, but ordinary builds against linked NATS 2.15.1 leave that tag unset.
The `//packages/envoy/scripts:forced_order_bus_v2_10_29_test` harness enables it with `natslive` for its host Go build against NATS 2.10.29; this host-Go-only tag has no Bazel configuration.

Every test target declares its non-source reads in `data` (a Bun target copies its declared files into `$TEST_TMPDIR` before running, so an undeclared read fails).
CI runs every test that may be sandboxed under linux-sandbox, and nowhere else.
The ci strategy is `.bazelrc`'s `test:ci --strategy=TestRunner=linux-sandbox,local`, explained in the section below.
The filesystem is read-only except the test's own directories (`$TEST_TMPDIR`, an empty `/tmp`), `/dev/shm`, and the job's Go build cache.
The test reaches the network unless it carries `block-network`.
A Go test that runs the host go in the checkout (`testcheckout`, `cmdtest`) runs there too: its go reads the module cache the job filled (`.github/actions/setup-bazel`'s `go-modules`) with `GOPROXY=off`, so it names a module the cache lacks rather than download it.
A target that cannot run sandboxed carries `tags = ["no-sandbox"]` (and `requires-network` where it pulls), with a comment that names what the sandbox refuses it, and still lists all inputs in `data`.

A `go_test_part` that uses a PostgreSQL target service names its own `services` list.
Its service choice then stays the same when its base's choice changes (`part_services` in `bazel/go/defs.bzl`).

A source-only `go_test_part` whose dependencies include server helpers sets `services = []` and `tags = ["no-test-services"]` (`bazel/go/defs.bzl`).
That route empties every service URL rather than inheriting a job's URL, without changing the part's selected tests or data.
The launcher child-start source walk (`launcher_norace_test`), daemon API census and supervise table pins, and Dispatch API source guards and repository walks run this way in `text-checks`.
Its arm64 runner has no service container and already fills the daemon's host-Go module cache.
This classification does not apply to memory-backed NATS bus/listener tests, core monitoring, bus locality, or the session client's PostgreSQL 16/PgBouncer test: they still start real servers.
Its separate PostgreSQL 18 service follows the pilot's move-or-wait decision.

The build-only forced-order harnesses `forced_order_inputs_test`, `forced_order_offline_v2_15_1_test` and `forced_order_offline_v2_10_29_test` use the same no-service class.
Their shell targets explicitly empty the service URLs and keep `block-network`.
`forced_order_offline_v2_15_3_test` is not build-only: it runs the natsgrant selection and keeps its NATS ownership and measured start.
No-service proof requires passing executed cases without a missing-service skip or a startup line; an absent start is not a zero-cost start.

A test that must hold an address off loopback in the closed network namespace `block-network` gives it, which holds `127.0.0.1/8` and `::1` alone, is the one case for `requires-fakeroot`: it goes in a target of its own, tagged `block-network` and `requires-fakeroot`, whose tests its package's own target skips, so every other test of its package keeps its user.
That target is a `go_test_part`, or a `go_test` of the test's own sources where a part would copy dependencies the test does not need, as `//packages/envoy/infra/core:core_monitor_test` leaves out the `testpg` of `core_test`.
With that tag linux-sandbox runs the target as root of the sandbox's own user namespace, which owns the network namespace, so the test may add the address over netlink: it takes the address from `packages/envoy/internal/testnetns`'s `OffLoopbackIPv4`, which adds `192.0.2.1/24` to a Bazel test's namespace that holds no address off loopback, as `//packages/envoy/infra/gcp:gcp_listener_test`, `//packages/envoy/internal/bus:bus_remote_test` and `//packages/envoy/infra/core:core_monitor_test` do.
Outside Bazel it changes no network, and a machine with no such address answers `testnetns.ErrNoAddress`, which each caller meets as it did before: a skip, or a failure that names it.

The worker image carries Bazel:
`bazel` and `bazelisk` on its `PATH` are the bazelisk of the `bazelisk` row of `.github/ci-tools.yaml`, and its `~/.bazeliskrc` points bazelisk at `/opt/bazelisk`, which holds the Bazel `.bazelversion` pins, so bazelisk runs that version with no download.
A Bazel at another version is not there and cannot be downloaded there:
set `BAZELISK_HOME` to a directory of your own under `$TMPDIR` for it.
In a Legion pod, pass `--output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m` and `--jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048` on single targets and run `bazel shutdown` when done (`skills/legion-worker/references/tools.md`).

## Every Bazel test runs under linux-sandbox, and the host go reads a full module cache

`.bazelrc`'s ci configuration runs a test that may be sandboxed under linux-sandbox alone (`test:ci --strategy=TestRunner=linux-sandbox,local`); `local` takes only a test tagged `no-sandbox` or `local`.
Bazel registers linux-sandbox only where the runner lets it make a user namespace, and Ubuntu 24.04's AppArmor default refuses one to an unconfined process, so `.github/actions/setup-bazel` sets `kernel.apparmor_restrict_unprivileged_userns=0` before the job's first Bazel command, and its step fails where the runner refuses.
Where linux-sandbox is not registered, Bazel falls back to processwrapper-sandbox without a word, which applies no `block-network` and mounts nothing read-only; with the strategy named, such a runner fails the job's first `bazel test --config=ci` instead ("'linux-sandbox' was requested for mnemonic TestRunner but no strategy with that identifier was registered").
The shard and alone jobs of `.github/workflows/dispatch-browser.yaml` run in a `container:`, which can neither write the sysctl nor make the namespace, and every test they run is tagged `no-sandbox`: setup-bazel finds `/.dockerenv` there, lifts nothing and writes `test:ci --strategy=TestRunner=local` into the job's `~/.bazelrc`.
The ci configuration also has linux-sandbox mount an empty memory filesystem at `/run/legion-test` for each test (`--sandbox_tmpfs_path`), outside every directory a role's namespace covers and short enough for a unix socket's path, where the launcher's tests lay their roles out (`LAUNCHER_TEST_LAYOUT_BASE`); linux-sandbox makes no mount point, so setup-bazel makes it on every bare runner, and processwrapper-sandbox and local ignore the flag.

`//packages/envoy/internal/bus:bus_test` and `//packages/envoy/cmd/listener:listener_test` set `TEST_TMPDIR=/run/legion-test` in their rule environment, overriding Bazel's default.
Their lost-stream-read timing tests need a memory-backed JetStream store, so `testnats.StartOnMemoryFilesystem` checks that root before creating the server and logs its filesystem type and actual store directory.
The mount is private to each linux-sandbox action and disappears when its namespace ends, even after a timeout.
Run these targets only after setup-bazel's bare-runner setup has allowed user namespaces and created the mount point, and with `--config=ci`, for example:

```sh
bazel test --config=ci //packages/envoy/internal/bus:bus_test //packages/envoy/cmd/listener:listener_test
```

Add `--config=race` for the race build.
Do not run these fixed-path target configurations locally against a shared directory or without their tmpfs mount: processwrapper-sandbox and local do not provide it.
For a development/plain-Go run, leave `TEST_TMPDIR` unset to use `/dev/shm`, or supply a memory-backed directory owned by that run.
Parts that run none of these timing tests (`bus_norace_test`, `bus_remote_test` and `listener_group1_test`) set `env = {}` so they do not inherit the override; a part with another intentional environment keeps it.

The main listener target's PostgreSQL service receives the same tmpfs-backed `TEST_TMPDIR`, and the bus target's other NATS stores use its own memory root too.
Include those storage conditions in the new pilot's startup and whole-action readings; measurements from the earlier storage conditions do not cover these actions.

A Go test that runs the host go in the checkout (`testcheckout`, `cmdtest`) runs in the sandbox too.
There the module cache is read-only, and every `go_test` runs with `GOPROXY=off` (`bazel/go/defs.bzl`), so its go fails at once, naming the module, where it would download one; `.github/actions/bazel-test` keeps the job's `GOCACHE` writable (`--sandbox_writable_path`).
Only the offline-policy fixtures of `//scripts:red_at_base_test` supply empty writable `GOMODCACHE` directories under their own scratch directory.
Those fixtures exercise the `GOPROXY=off` refusal rather than a filesystem write refusal.
The harness's other cases inherit the read-only module cache, including the unavailable-dependency Go line and e2e driver.
The tool does not make the inherited cache writable.
A job whose Go tests run the host go names the workspace modules they build in setup-bazel's `go-modules`, and setup-bazel's step "Fill the module cache the host go of the job's Go tests reads" loads every package and test of those modules, with no build tag and with every tag of `//BUILD.bazel`'s `gazelle:build_tags` line: first with `GOPROXY=off`, and where that names a module the cache lacks, again through the job's proxy, and then once more with `GOPROXY=off`, whose verdict fails the step.
So it fetches only what the job's Go family lacks, the trees Go reads to rule out an ambiguous import among them too; a `go mod download` would fetch again the zip of every module the restore brought (.github/ci-notes/ci-caches.md#why-the-fills-delete-the-module-zips).
In a 2-CPU pod, `packages/envoy` took 89 s and 1.1 GB from an empty module cache, and 23 s on the full one.
A Bun suite or harness that runs the host go outside the sandbox (`no-sandbox`, `requires-network`) still fetches what the cache lacks, through the job's `GOPROXY`, which it takes by `env_inherit`: `.bazelrc` passes none.

Each test's strategy is in its job's BEP file (`TestResult.executionInfo.strategy`) and each target's tags in its `TargetConfigured` event, so a run shows every executed test that ran outside linux-sandbox without a `no-sandbox` or `local` tag, one line each (its leg, label, strategy and status), and prints nothing when there is none:

```sh
gh run download <run id> -R cybermonklabs/legion -p 'bazel-bep-*' -D bep
for bep in bep/bazel-bep-*/bep.json; do
  jq -n -r --arg leg "$(basename "$(dirname "$bep")")" '
    [inputs] as $events
    | ($events | map(select(.id.targetConfigured) | {key: .id.targetConfigured.label, value: (.configured.tag // [])}) | from_entries) as $tags
    | $events[]
    | select(.id.testResult and .testResult.cachedLocally != true)
    | .id.testResult.label as $label
    | select(($tags[$label] // []) | any(. == "no-sandbox" or . == "local") | not)
    | select(.testResult.executionInfo.strategy != "linux-sandbox")
    | [$leg, $label, (.testResult.executionInfo.strategy // "none"), .testResult.status] | @tsv' "$bep"
done
```

Over text-checks' BEP of run 47619997573, which ran before the strategy was named, it prints its 34 sandboxed tests with `processwrapper-sandbox`, and none of its 9 `no-sandbox` ones.
