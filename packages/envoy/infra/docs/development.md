# Changing the module

[Envoy infrastructure](../README.md)

Run Go commands from `packages/envoy/infra`. The root `go.work` includes this module, but
`./...` from `packages/envoy` does not reach it. See the [module guide](../AGENTS.md).

```bash
gofmt -l .
go vet -tags pulumilive,natslive ./...
go test ./...                                   # unit tests
go test -count=1 -run '<name>' ./gcp/           # one test
go test -count=1 -timeout 30m -tags natslive ./core/ ./seed/ ./gcp/
go test -count=1 -tags pulumilive -v -timeout 15m ./host/
```

The unit tests need no Pulumi CLI and no Docker. The `gcp` ones run the rendered shell scripts
under `/bin/sh` (`ENVOY_TEST_SHELL=bash` runs them under bash) and need `curl`, `jq`, `openssl`,
`blkid`, `mkfs.ext4` and GNU `cmp` on the machine; without one they fail, they do not skip.

See the [data-disk tests](../gcp/data_disk_test.go) and [tailnet Service tests](../gcp/tailnet_service_test.go)
for the shell fixture setup.
The `natslive` tests run a real NATS server. Bazel's package build files
([core](../core/BUILD.bazel), [seed](../seed/BUILD.bazel), [gcp](../gcp/BUILD.bazel)) declare their
tools and other inputs. The Google Cloud targets use the `clustered_hub` tool for Helm, the
NATS server, the configuration reloader and the Prometheus exporter. Under Bazel they run
these programs from runfiles and do not fetch or build them during the test. The pod tests
dial `127.0.0.2`, which a wildcard bind serves but a bind to `127.0.0.1` does not.
When run directly with Go, the Google Cloud tests use the same pinned releases. Read the
package's test setup before running it directly.

The `pulumilive` tests need the `pulumi` CLI, `ENVOY_SMOKE_HELD_PORT_IMAGE` and
`ENVOY_INFRA_DOCKER_PLUGIN`; without them a test fails and prints the commands that build both.
Keep `-count=1`: the test cache cannot see a rebuilt image behind a fixed tag. Under `go test`
the tests build the envoy-infra plugin they run themselves. Under Bazel they run the plugin
binary Bazel builds for them,
`//packages/envoy/infra/cmd/pulumi-resource-envoy-infra:pulumi-resource-envoy-infra-live`, from
their runfiles, and fail without it.

The package build files declare the test targets, including the
[host provider integration test](../host/BUILD.bazel).

The [release workflow](../../../../.github/workflows/release.yaml) selects the
plugin's release inputs in its “Plan every release” step.
They include packages reached by `go list -deps ./cmd/...`, including packages in Envoy's parent module.
The infrastructure [README](../README.md) and topic pages do not trigger a plugin release.

The separate `aws-provider.yaml` workflow reserves the fixed `pins.json` version at its source before preparing or building it.
Every reservation refusal fails that run, including one caused by changed workflow files on `main`.
An incomplete same-source release takes the `finish` route even when its reservation job is skipped.
A different source at that reserved version refuses; changed source inputs need the next `pins.json` build number.

## Test and development servers

A test or a dev rig that starts a listener on a NATS server of its own provisions that server
first, with the one fixture helper: `internal/bus/bustest` in Go (`Provision` or `ProvisionURL`, or
a connection marked with `Connect`/`Fixture` for a store opened in the test's own process), and the
`internal/testnats/cmd/fixturebuckets` command in a script, which refuses a server that is not on
loopback. Provisioning marks the server (`ENVOY_TEST_FIXTURE`), and refillrig's commands that create
or recreate a copied bucket refuse a server without that mark.
