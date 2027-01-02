# Running the tests on an operator's executor service

`.bazelrc` defines a `remote` configuration for a run on a Remote Execution API (REAPI) executor service.
It names no service: this repository holds no executor address, instance name or credential, and builds and tests with no operator file.
An operator's file supplies them, and the operator passes it to Bazel as a startup option:

```bash
bazel --bazelrc=<the operator's file> test --config=remote \
  --extra_execution_platforms=//bazel/remote:linux_<arch> --platforms=//bazel/remote:linux_<arch> <targets>
```

Bazel reads a `--bazelrc` file after the repository's `.bazelrc`, so its `build:remote` lines add to the repository's.
Run it on a host of `<arch>`, `x86_64` or `arm64`: repository rules pick host binaries for the client's architecture (`bazel/bun/repositories.bzl`), so each architecture has a client of its own.

## The operator's file

It holds:

- `build:remote --remote_executor=grpcs://<executor>.internal.example:443`, the service's address.
- `build:remote --remote_instance_name=<instance>`, the instance the service runs this repository's actions under.
- One credential route: `build:remote --credential_helper=<executor>.internal.example=<path to a helper>`, or `build:remote --tls_client_certificate=<path>` with `build:remote --tls_client_key=<path>`.
- `test:remote --test_env=LEGION_PLATFORM=<digest>` when the client runs local-only test actions with system programs.

Put the pinned executor image in the execution platform so a change to the image changes remote action keys.

The executors build the prepared PostgreSQL database and restore it in the tests that use it.
PostgreSQL clones it only where GNU libc has the version that it was made with, so give all executors of a run one image.
A server refuses an archive of another version, and its message names both versions.
The `postgres_dispatch_client` service uses a snapshot action that runs on the Bazel client, where its test also runs.

Keep the file outside this checkout: every file of the checkout is an input of the tests that read the whole tree.

## GitHub Actions

On a pull request, the GitHub Actions workflow runs the small tests that the comparison base's `.github/scripts/ci-required.py` selects for the change, on the head merged into its base branch; [Running tests with Bazel](../../docs/testing/running-tests-with-bazel.md) says what a merge bot staging push and `Main cache` run.
When the step has the secret below and an OIDC token, the comparison base's `.github/scripts/ci-required.py` also selects the docs site's checks on each pull request that is not a draft, as `CONTRIBUTING.md` says under "Pull requests and merging".
Without the secret, as on a pull request from a fork or from Dependabot, it adds none of them to every pull request, since the runner has no cache for the build's inputs; a change in `docs/site` still selects that package's small tests.
Once the secret is set, a docs site build that fails on `main` fails the `ci` of every such pull request until a change takes `//docs/site:build` out with `KNOWN_FAILURES`, as `CONTRIBUTING.md` says.
With the secret `BUILD_SERVICE` of the `build-service` environment, `.github/scripts/build-service.sh` signs in to the operator's build service with the job's GitHub OIDC token, and each build and test of the "Build and test" step runs its actions there, on instance `rocq/legion-ci`.
The script also passes `--remote_cache_compression`: the build service announces ZSTD, and Bazel then compresses each blob of 100 bytes or more that it sends to or receives from the service. Most of what a job receives is the tests' `test.log` files. Bazel downloads each test's log whatever `--remote_download_regex` says, since the log is the test action's standard output, and Bazel downloads the standard output and error of each remote action, also on a cache hit.
The `ci`, `package-part` and `main-cache` jobs name that environment with `deployment: false`, so GitHub records no deployment for them, and the identity provider admits a token only when its job names an environment of that name.
The secret holds the identity provider, the service account, the project of the build service's caller values and the workers' image: names that no file of this public repository may hold. The instance name is not private, and the script holds it.
The `ci`, `package-part` and `main-cache` jobs and the larger tests grant `id-token: write`. Without the secret (a fork's pull request), or in a job without that permission, the step says so and the actions run on GitHub's runner, with no remote cache. Once both are there, a sign-in that fails fails the step.
A job that signs in also needs the repository secret `BUILD_SERVICE_TAILNET`: with it, the job joins the build service's private network before "Build and test" (`build-service.sh tailnet`, then `tailscale/github-action`), and the sign-in reaches the build service by its private name, which it asks the resolver that the secret names for. Without it, such a job's sign-in fails the step and names the missing secret. A run without `BUILD_SERVICE` does not join. Only those two steps read `BUILD_SERVICE_TAILNET`, since Bazel writes its whole environment into its event file: `tailnet` leaves the resolver in a private directory for the sign-in, and `check-ci-workflow-steps.sh` refuses the secret in any other step.
Bazel writes its options into the event files and execution logs that CI uploads as a public artifact. So once the job signs in, Bazel writes those files into a private directory, and the script moves each into the upload directory only as a finished copy with each private value replaced by x's.
The deployment runs [the full suite](../../docs/deployment.md#the-full-run-of-main) with its own build service.
Configure that suite's build service in the deployment.

## The platforms and the property sets

`//bazel/remote:linux_x86_64` and `//bazel/remote:linux_arm64` set the execution properties `OSFamily=linux` and `arch`, `x86_64` or `arm64`.
The service receives an action's execution properties, never Bazel's constraints, so `arch` is how a pool knows an action's architecture.
A test asks for a capability with an execution property of the `test` group, `test.<capability>` in its `exec_properties`, which Bazel gives the test's action alone, without the prefix.
A key without the prefix reaches every action of the target, not just its tests. Leave `arch` and `OSFamily` to the execution platform.

`property-sets.json` lists the architecture and capability combinations that the executor pools serve.
An operator serves each listed pair with one executor pool, on that pair's architecture, whose workers' platform holds the pair's properties and `OSFamily=linux`.
An action whose properties no pool serves fails, and `--noremote_local_fallback` keeps it from running on the client instead.

## The capability contracts

Each capability's executor provides the following environment to tests that declare the corresponding execution property.

| Property | The tests it is for | What the executor keeps |
| --- | --- | --- |
| `postgres=1` | `job-service=postgres` (`job_services`) | A PostgreSQL server at 127.0.0.1:5432, user `postgres`, password `ci`, with no TLS |
| `nats=1` | `job-service=nats` | A NATS server with JetStream at 127.0.0.1:4222, its monitor at 127.0.0.1:8222 |
| `browser=1` | `browser` | Browser runtime dependencies and at least 2 GiB of shared memory |
| `docker=1` | `requires-docker` | The test Docker's contract in `bazel/sh/defs.bzl`: the test can start its declared images and reach the daemon only through its declared route. The other routes stay closed. |
| `userns=1` | `requires-userns` | Unprivileged user namespaces |
| `network=1` | `requires-network` without `requires-docker` | Egress to the internet. Such a test stays `external`, so its result is never cached |
| `memory=cpu16` | A test whose `exec_properties` has `"test.memory": "cpu16"`: the race-built dispatch API tests with PostgreSQL that the CPU holds back on 4 CPUs, the parts that `test_parts(cpu16_parts = ...)` names (`packages/envoy/internal/dispatch/api/tests/parts.bzl`), and the two two-build suites `dispatch_twobuild_previous_test` and `dispatch_twobuild_same_test` of `packages/envoy/cmd/dispatch`, with the tests they run apart | One test at a time, with 16 CPUs and 32 GiB of its own |

Each pool but the `memory=cpu16` one also lets a test trace the processes it starts with `ptrace`, as strace does; such a test needs no tag and no property.
A test that asks for `memory=cpu16` must not trace.

A test that must run alone carries `exclusive-if-local` and `cpu:16`.
On a developer's machine or in a CI leg, Bazel runs it alone, as it ran an `exclusive` test.
Bazel keeps an `exclusive` test off any executor (`no-remote-exec`), and sends an `exclusive-if-local` one to the executor with the platform's properties alone: `cpu:16` is a tag, not an execution property, so no pool reads it.
So `cpu:<N>` reserves N CPUs of the machine that runs Bazel, in a CI leg or on a developer's machine, and on an executor the test's own parallelism, such as its `-test.parallel`, is its only bound.

Bazel runs a test tagged `local`, `no-remote`, `no-remote-exec` or `exclusive`, or one whose rule sets `local = True`, on the machine that runs Bazel, and `--noremote_local_fallback` does not stop it.
Both tests in `//tools/testservices/sandboxcanary` use `no-remote` to check the runner's own sandbox and its mounted `/etc/hosts`. They must not use an executor's sandbox or a remote test result. Unlike `local`, `no-remote` keeps the sandbox enabled.
`//packages/daemon/internal/memoryguard:memoryguard_real_child_test` uses `no-remote` because an executor starts each test at `oom_score_adj` 1000, the highest score, so the test could not see the guard raise it.
The full-suite runner must allow this for the tests tagged `requires-docker` or `requires-userns`: `test_tags` (`bazel/sh/deadline.bzl`, which `bazel/sh/defs.bzl` re-exports) adds `no-remote-exec` to each, so they use the runner's test Docker or unprivileged user namespaces rather than a remote worker.
`property-sets.json` lists no pool with egress, so a build action that reads the network runs there too: `GoModuleProxy`, `DispatchReleaseFetch`, `DispatchReleaseSource` and `ProofSdkOfflineFetch` carry `no-remote-exec` beside `requires-network`.
When the remote cache holds no result for one, that machine needs egress to `proxy.golang.org` and the hosts its downloads redirect to (such as `storage.googleapis.com`), to `sum.golang.org`, to `registry.npmjs.org` and to `github.com` and `codeload.github.com`.
With `--repo_env=LEGION_DOWNLOAD_MIRROR_PREFIX=http://<host>/`, `DispatchReleaseFetch` asks that mirror for its archive before `github.com`, and with `--repo_env=LEGION_NPM_MIRROR=http://<host>/`, the first Bun install of `DispatchReleaseSource` reads that npm registry; each reads its origin where the mirror fails (`packages/envoy/scripts/defs.bzl`).
`BaselineHistory` carries `block-network` instead (`packages/envoy/internal/dispatch/store/cmd/baseline/history_fixture.bzl`): its repository rule downloads its inputs on the machine that runs Bazel, and the action builds from them without the network.
`//docs/site:build` runs on an executor, as the Dispatch browser tests do: it starts its own PostgreSQL and browser there, and the executor caches its result.
