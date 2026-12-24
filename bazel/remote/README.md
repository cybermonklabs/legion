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
Each pull request's graph checks (`.github/scripts/graph-checks.sh`) run `bazel test --config=remote` with no operator file, so an option of the repository's `remote` lines that the pinned Bazel refuses fails the pull request, not a runner's staging.

## The operator's file

It holds:

- `build:remote --remote_executor=grpcs://<executor>.internal.example:443`, the service's address.
- `build:remote --remote_instance_name=<instance>`, the instance the service runs this repository's actions under.
- One credential route: `build:remote --credential_helper=<executor>.internal.example=<path to a helper>`, or `build:remote --tls_client_certificate=<path>` with `build:remote --tls_client_key=<path>`.
- `test:remote --test_env=LEGION_PLATFORM=<digest>` when the client runs local-only test actions with system programs.
- `test:remote --test_env=LEGION_SERVICE_IMAGES=<identity>` and `test:remote --test_env=LEGION_SERVICE_SETTINGS=<identity>` for a test's service image and settings.

Put the pinned executor image in the execution platform so a change to the image changes remote action keys.

Keep the file outside this checkout: every file of the checkout is an input of the tests that read the whole tree.

## The platforms and the property sets

`//bazel/remote:linux_x86_64` and `//bazel/remote:linux_arm64` set the execution properties `OSFamily=linux` and `arch`, `x86_64` or `arm64`.
The service receives an action's execution properties, never Bazel's constraints, so `arch` is how a pool knows an action's architecture.
A test asks for a capability with an execution property of the `test` group, `test.<capability>` in its `exec_properties`, which Bazel gives the test's action alone, without the prefix.
A key without that prefix would reach every action of the target, its builds included, and `arch` and `OSFamily` are the platform's, so the test selection refuses a test whose `exec_properties` hold a key without the prefix, `test.arch` or `test.OSFamily`.

`property-sets.json` lists each (architecture, set) pair that a test asks for: the test's capabilities and the `arch` of its class (`.github/scripts/ci-targets/targets.py`: the arm64 class runs on arm64, the x86_64 and browser classes on x86_64).
The test selection refuses a test whose pair the list does not hold, and the group route, which selects from all of `//...`, also refuses a listed pair that no test asks for.
An operator serves each listed pair with one executor pool, on that pair's architecture, whose workers' platform holds the pair's properties and `OSFamily=linux`.
An action whose properties no pool serves fails, and `--noremote_local_fallback` keeps it from running on the client instead.

## The capability contracts

Each capability's executor keeps the contract that CI's legs keep today for the tests with that tag.

| Property | The tests it is for | What the executor keeps |
| --- | --- | --- |
| `postgres=1` | `job-service=postgres` (`job_services`) | A PostgreSQL server at 127.0.0.1:5432, user `postgres`, password `ci`, no TLS, with the settings of `.github/workflows/ci.yaml`'s `services.postgres.command` |
| `nats=1` | `job-service=nats` | A NATS server with JetStream at 127.0.0.1:4222, its monitor at 127.0.0.1:8222 |
| `browser=1` | `browser`, `leg-prepare:dispatch-host` | The browser image of `ci.yaml`'s `test-browser` job, and `/dev/shm` of at least 2 GiB |
| `docker=1` | `requires-docker` | The test Docker's contract of `bazel/sh/defs.bzl` and `packages/envoy/internal/dockercanary`: the images that the test declares, a daemon that the test reaches through its declared route alone, and the other routes closed. The canary runs on this pool and passes |
| `userns=1` | `requires-userns` | Unprivileged user namespaces |
| `network=1` | `requires-network` without `requires-docker` | Egress to the internet. Such a test stays `external`, so its result is never cached |
| `cpus=<N>` | `cpu:<N>` | N CPUs for the test |

A test that must run alone carries `exclusive-if-local` and `cpu:16`.
On a developer's machine or in a CI leg, Bazel runs it alone, as it ran an `exclusive` test.
Bazel keeps an `exclusive` test off any executor (`no-remote-exec`), and sends an `exclusive-if-local` one to the executor with the platform's properties alone: `cpu:16` is a tag, not an execution property, so no pool reads it.

Local Go test shards can override the test's default `cpu:<N>` and `resources:memory:<MiB>` tags with `go_test(shard_resources = {shard_number: {"cpu": N, "memory": MiB}})`.
The numbering starts at 1, and each override sets only the resources it names.

Bazel runs a test tagged `local`, `no-remote`, `no-remote-exec` or `exclusive`, or one whose rule sets `local = True`, on the machine that runs Bazel, and `--noremote_local_fallback` does not stop it.
So on every route the test selection refuses such a test and names it, and a pull request that adds one fails before a runner's staging would run it on the runner's own host.
The one exception is `no-remote-exec` on a `requires-docker` or `requires-userns` test: `bazel/sh/defs.bzl`'s `test_tags` adds it to each such test and to no other, so the test runs where the CI job runs, on a leg that starts the test Docker or allows user namespaces, and the `docker=1` and `userns=1` pools take none of them.
