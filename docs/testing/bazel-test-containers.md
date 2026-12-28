# Tests that start containers

A test that starts containers is tagged `requires-docker` and names each image in `images`: an `oci_load` target of `//bazel/images`.
`bazel/images/images.MODULE.bazel` pins each pulled image by digest; `bazel/images/tags.bzl` sets its local tag.
When an image changes, update the pull and its loader together.
`go_test`, `go_test_part`, `go_tagged_test`, `bun_test`, `with_tools_test` and `tool_harness_test` take `images`; a part starts its base's images unless it names its own, and `images = []` starts none.
A `go_test_part` with `deadline = 0` loads none, so it is refused images, its base's included; one with `shared = True` loads them under its own wrapper.
The target runs `bazel/tools/with-tools.sh`, which runs each loader (a `docker load`) before the test, so the image's bytes are inputs of the test's key: the test runs in the sandbox with `requires-network` and no `external`, and Bazel reuses its result until a digest or another input changes.
The test starts each image by its tag, which its target passes in `env` from `IMAGE_TAGS` (`LEGION_TEST_CANARY_IMAGE` for `//packages/envoy/internal/dockercanary:dockercanary_test`), never by its digest: a loaded tarball records no registry digest, so a digest makes Docker pull.
Testcontainers' reaper is off (`TESTCONTAINERS_RYUK_DISABLED=true`), since its own image would be one more pull.
`//packages/envoy/internal/cipher/natscallout:natscallout_natslive_test` and `//packages/envoy/internal/testnats:testnats_natslive_test` each declare `//bazel/images:ci_nats_hub`, the pull of `testnats.HubImage`'s digest, and pass its `IMAGE_TAGS` tag in `LEGION_TEST_NATS_HUB_IMAGE` to `testnats.StartHubImage`.
The capped-expiry, notification-source refusal and announced-release tests start the image with this helper, each on a configuration of its own.
The helper logs `candidate_revision=<revision>` before starting the image, using trimmed `TESTED_SHA`, then trimmed `GITHUB_SHA`, then the build version; `natscallout_natslive_test` inherits both revision variables.
It refuses a missing Bazel image setting, and a tag that does not name the start of `testnats.HubImage`'s digest; outside Bazel it keeps `testnats.HubImage`, the deployment digest, as its default.
It requires the reaper to be off, disables all host-port publishing with `testbridge.NoPublish()` and returns the NATS URL at port 4222 on the container's default bridge address.
The test process must reach that bridge directly; a remote daemon, rootless Docker or Docker Desktop does not provide that route.
A file the test gives a container goes in by `docker cp` (Testcontainers' copy to a container), not by a bind mount: the daemon reads a mount's source on its own host, where the sandbox's `/tmp` is not.
`requires-docker` takes none of `block-network`, `local` and `no-sandbox`; a Go service owner (`services`) may take images, and then runs in the runner's network namespace rather than under `block-network`, while a `harness_test` or `bun_test` owner takes none, since its runner loads none; each of `images` is a loader of `bazel/images/tags.bzl`; and no `env` value may be the tag of a loader the test's `images` do not name, since the requires-docker tests of a job share one image store, where another target's image may already be.
`docker_refusal` in `bazel/sh/defs.bzl` gives each refusal, and `bazel/go/testdata/wrapped/contract.bzl` holds the macros to them.

`bazel/tools/test-docker.sh` describes the isolated Docker daemon these targets expect on a test runner.
That Docker cannot pull; its containers reach no address outside its own networks, the runner included, also when one runs on the runner's own network (`NetworkMode: host`), since every container is in a cgroup the rules close as they close the test's; and the test, which joins a cgroup of that script's, reaches that Docker's networks, where every container of the job's requires-docker tests is, and, on loopback, TCP ports of the local port range alone: the range Docker publishes from, and also where any other loopback listener of that range answers (a server another test's container runs on the runner's network, whichever Docker started it, the Bazel server's command port, the rules_itest services of tests running at the same time).
A container may bind-mount a path of the runner, but to the test Docker the job Docker's socket is `/dev/null` and `/run/containerd` an empty directory, so such a mount gives no socket of the job's Docker or containerd; any other mounted file is in no key.
The resolver and loopback ports outside the local port range are closed to the test.
A test that starts a loopback server binds port 0.
No container a test starts publishes a host port that Docker chooses ([A container a test starts publishes no host port that Docker chooses](a-container-a-test-starts-publishes-no-host-port-that-docker-chooses.md#a-container-a-test-starts-publishes-no-host-port-that-docker-chooses)):
the test dials a container at its address on that Docker's networks, or runs its server on the runner's network on a port the kernel chose.
In CI, `bazel/tools/with-tools.sh` refuses to run a container test unless the runner supplies the isolated daemon.
On a developer machine the test reaches the machine's own Docker (`DOCKER_HOST` where set), which nothing closes, so a pass there proves less than CI's.
A test that starts NATS through `packages/envoy-client/test/nats-server.ts` (`//packages/envoy-client:bun_test`, and the reply-grant rows of `claude-envoy` and `pi-envoy`) runs the server on the Docker daemon's network (`--network host`), so it needs a Docker that shares the test's network namespace.
Centrally that is the isolated test daemon; on a developer machine it can be a rootful Docker on the same Linux host.
With a rootless Docker, Docker Desktop, or a developer container on the host's Docker socket, the start fails and its error names that namespace.
rules_oci fetches the images with the credentials in `~/.docker/config.json`: a stale ghcr.io credential there fails the fetch with HTTP 403, and `DOCKER_CONFIG=$(mktemp -d) bazel test ...` fetches them anonymously, as the copies are public.
`//packages/envoy/internal/dockercanary:dockercanary_test` is the canary of the contract: the declared image starts, publishes no host port and answers at its address on the default bridge and on a network of the test's own, an undeclared one cannot start, neither the test nor a container of it, bridged or on the runner's network, reaches the internet, a resolver, the job's loopback servers or the runner, and a container that mounts the job Docker's socket finds none; each refused reach stands beside one by the same means that must succeed.
