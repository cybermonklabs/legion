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

`//BUILD.bazel`'s `gazelle:build_tags` list makes Gazelle include tagged Go files in their targets' `srcs`; it does not enable those tags when compiling a target.
`rules_go` still applies each file's `//go:build` constraints.
The list includes `natsv2_10_29` so the two version-only bus tests belong to `bus_test`, but ordinary builds against linked NATS 2.15.1 leave that tag unset.
The `//packages/envoy/scripts:forced_order_bus_v2_10_29_test` harness enables it with `natslive` for its host Go build against NATS 2.10.29; this host-Go-only tag has no Bazel configuration.

Every test target declares its non-source reads in `data` (a Bun target copies its declared files into `$TEST_TMPDIR` before running, so an undeclared read fails).
CI runs every test that may be sandboxed under linux-sandbox, and nowhere else (`.bazelrc`'s `test:ci --strategy=TestRunner=linux-sandbox,local`; "Every Bazel test runs under linux-sandbox, and the host go reads a full module cache" below): the file system is read-only there but for the test's own directories (`$TEST_TMPDIR`, an empty `/tmp`) and the job's Go build cache, and the test reaches the network unless it carries `block-network`.
A Go test that runs the host go in the checkout (`testcheckout`, `cmdtest`) runs there too: its go reads the module cache the job filled (`.github/actions/setup-bazel`'s `go-modules`) with `GOPROXY=off`, so it names a module the cache lacks rather than download it.
A target that cannot run sandboxed carries `tags = ["no-sandbox"]` (and `requires-network` where it pulls), with a comment that names what the sandbox refuses it, and still lists all inputs in `data`.

A test that must hold an address off loopback in the closed network namespace `block-network` gives it, which holds `127.0.0.1/8` and `::1` alone, is the one case for `requires-fakeroot`: it goes in a `go_test_part` of its own, tagged `block-network` and `requires-fakeroot`, whose `of` skips it, so every other test of its package keeps its user.
With that tag linux-sandbox runs the part as root of the sandbox's own user namespace, which owns the network namespace, so the test may add the address over netlink, as `//packages/envoy/infra/gcp:gcp_listener_test` adds `192.0.2.1/24` (`packages/envoy/infra/gcp/clusteredhub_listener_address_linux_test.go`).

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

A Go test that runs the host go in the checkout (`testcheckout`, `cmdtest`) runs in the sandbox too.
There the module cache is read-only, and every `go_test` runs with `GOPROXY=off` (`bazel/go/defs.bzl`), so its go fails at once, naming the module, where it would download one; `.github/actions/bazel-test` keeps the job's `GOCACHE` writable (`--sandbox_writable_path`).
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
