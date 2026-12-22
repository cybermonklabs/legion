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
- Where a test reads `LEGION_RUNNER_TOOLS`, `LEGION_SERVICE_IMAGES` or `LEGION_SERVICE_SETTINGS`, set its `test:remote --test_env` value from the executor's stable tool, image or service identity. Do not use a run ID.

Keep the file outside this checkout: every file of the checkout is an input of the tests that read the whole tree.

## GitHub Actions

Pull requests build affected targets and run affected small tests on the job runner.
Pushes to `main` and merge-train branches run the full suite.
They use remote execution when the deployment sets the `BAZEL_REMOTE_EXECUTOR` repository secret.

Set `BAZEL_REMOTE_INSTANCE` as a repository variable. Set these other values as repository secrets so GitHub masks them before it prints the job's environment:

- `BAZEL_REMOTE_EXECUTOR`: the reachable `grpcs://` address for execution and caching.
- `BAZEL_REMOTE_AUDIENCE`: the audience the service expects in the GitHub identity token.
- `BAZEL_REMOTE_CA_CERTIFICATE`: the PEM certificate that signs the service certificate.
- `BAZEL_REMOTE_IMAGE`: the executor's `docker://…@sha256:…` image, which Bazel includes in remote action keys.

The service must accept only the configured repository and workflow on the allowed push refs.
The credential helper asks GitHub for a short-lived token only when Bazel calls that service.
Before uploading the reports, the job removes private executor settings and worker hostnames while keeping test outcomes and execution strategies.
Tests marked `no-remote-exec` still run on the job runner.
The generated execution platform keeps the Linux/x86-64 constraints and sends only `container-image` to the shared pool.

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
| `browser=1` | `browser`, `leg-prepare:dispatch-host`, `leg-prepare:docs-chromium` | Browser runtime dependencies and at least 2 GiB of shared memory |
| `docker=1` | `requires-docker` | The test Docker's contract in `bazel/sh/defs.bzl`: the test can start its declared images and reach the daemon only through its declared route. The other routes stay closed. |
| `userns=1` | `requires-userns` | Unprivileged user namespaces |
| `network=1` | `requires-network` without `requires-docker` | Egress to the internet. Such a test stays `external`, so its result is never cached |
| `cpus=<N>` | `cpu:<N>` | N CPUs for the test |

A test that must run alone carries `exclusive-if-local` and `cpu:16`.
On a developer's machine or in a CI leg, Bazel runs it alone, as it ran an `exclusive` test.
Bazel keeps an `exclusive` test off any executor (`no-remote-exec`), and sends an `exclusive-if-local` one to the executor with the platform's properties alone: `cpu:16` is a tag, not an execution property, so no pool reads it.

Bazel runs a test tagged `local`, `no-remote`, `no-remote-exec` or `exclusive`, or one whose rule sets `local = True`, on the machine that runs Bazel, and `--noremote_local_fallback` does not stop it.
