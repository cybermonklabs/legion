# Changing the module

[Envoy infrastructure](../README.md)

Run Go commands from `packages/envoy/infra`. The root `go.work` includes this module, but
`./...` from `packages/envoy` does not reach it. See the [module guide](../AGENTS.md).

```bash
gofmt -l .
go vet -tags natslive ./...
go test ./...                                   # unit tests
go test -count=1 -run '<name>' ./gcp/           # one test
go test -count=1 -timeout 30m -tags natslive ./core/ ./seed/ ./gcp/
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

The [host provider tests](../host/BUILD.bazel) check the resources the host listener declares. The
[held-socket test](../host/heldportwrapper/BUILD.bazel) runs the listener without Docker.

The [release workflow](../../../../.github/workflows/release-envoy-infra.yaml) selects the
plugin's release inputs in its “Determine next version” step. They include packages reached by
`go list -deps ./cmd/...`, including packages in Envoy's parent module. The infrastructure
[README](../README.md) and topic pages do not trigger a plugin release.

## Test and development servers

A test or a dev rig that starts a listener on a NATS server of its own provisions that server
first, with the one fixture helper: `internal/bus/bustest` in Go (`Provision` or `ProvisionURL`, or
a connection marked with `Connect`/`Fixture` for a store opened in the test's own process), and the
`internal/testnats/cmd/fixturebuckets` command in a script, which refuses a server that is not on
loopback. Provisioning marks the server (`ENVOY_TEST_FIXTURE`), and refillrig's commands that create
or recreate a copied bucket refuse a server without that mark.
