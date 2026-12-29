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

The [planning workflow](../../../../.github/workflows/release-plan-reserve.yaml) freezes the plugin's release inputs before tag reservation.
They include packages reached by `go list -deps ./cmd/...`, including packages in Envoy's parent module.
The infrastructure [README](../README.md) and topic pages do not trigger a plugin release.
Builds run outside `release-production`; publication holds the `release-publish-infra` queue and revalidates the exact source tag and public-release coverage before writing.
Bare reservations, drafts and prereleases do not advance the previous-release boundary.

The separate `aws-provider.yaml` workflow reserves the fixed `pins.json` version before preparing or building it.
Every reservation refusal fails that run, including proven workflow drift.
An incomplete same-source release takes the `finish` route when reservation is skipped.
A different source at that reserved version is refused; changed source inputs need the next `pins.json` build number.
Component publication checks that its pinned provider is public without requiring that older provider's tag to point at the component's source.

## Test and development servers

A test or a dev rig that starts a listener on a NATS server of its own provisions that server
first, with the one fixture helper: `internal/bus/bustest` in Go (`Provision` or `ProvisionURL`, or
a connection marked with `Connect`/`Fixture` for a store opened in the test's own process), and the
`internal/testnats/cmd/fixturebuckets` command in a script, which refuses a server that is not on
loopback. Provisioning marks the server (`ENVOY_TEST_FIXTURE`), and refillrig's commands that create
or recreate a copied bucket refuse a server without that mark.

## Regenerating hub fixtures

Run these commands from `packages/envoy/infra`.
They write rendered files from their source configuration, not hand-edited replacements:

```sh
go test ./core -run '^(TestEachStepRendersItsGolden|TestAPrivateHubsStepRenderKeepsBothTags|TestTheDefaultRenderIsMainsButTheBarrierDenyAndDispatchsControlReads)$' -update-step-goldens
go test ./core -run '^TestWaitingItemsCollectorAlertInputsAreCurrent$' -update-waiting-items-metrics
go test ./gcp -run '^TestCloudConfigParsesBackIntoTheSameDocument$' -update-hub-goldens
PRODUCTION_RENDER_OUT=$PWD/gcp/testdata/production-render.golden go test ./gcp -run '^TestProductionRender$'
```

From `packages/envoy`, regenerate the alert rule render with:

```sh
go test ./alertrules -run '^TestTheCommittedRenderIsAFreshRender$' -update
```

Run `bazel run //:gazelle` from the repository root after changing Go source files.
