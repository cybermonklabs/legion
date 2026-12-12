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

`go_test` and `harness_test` accept `services = ["postgres"]`, `["postgres_pg_stat"]`, or `["seaweedfs"]`, including combinations.
`bazel/go/services.bzl` maps each name to its server and the environment variables its tests read.
The macros wrap an opted-in target in a `rules_itest` `service_test`.
They wait for its health checks before the test starts and stop its servers when the target ends.

An opted-in `go_test` runs its generated `_inner` and `_run` targets only through that wrapper.
They carry `manual`, so `bazel-shards plan` leaves them out unless a configuration of `.github/ci/configurations.json` names them.
`services` defaults to empty, so existing targets keep their rules, tags, environment and job services.

`bazel/postgres` supplies checksum-pinned PostgreSQL 18, PostgreSQL 16 and PgBouncer archives.
`bazel/seaweedfs:weed` supplies checksum-pinned SeaweedFS.
Cipher's `storetest` can read `BROKER_TEST_POSTGRES` as the runfiles path of `//bazel/postgres:bin_postgres`, with `//bazel/postgres:postgres` in `data`.
Without that variable, its own-server helper keeps the host `pg_config`/`PATH` lookup.

Envoy's `tests3` accepts `TESTS3_WEED` as the runfiles path of `//bazel/seaweedfs:weed`, with that label in `data`.
It also accepts the endpoint and supporting variables supplied by the `seaweedfs` service.
Without either opt-in, `tests3` keeps its container route.
