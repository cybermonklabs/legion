# Notes for the envoy-infra-go targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from envoy-infra-go.
A value's own arithmetic stays beside the value.

[Source context for “The envoy-infra module, its workspace and its live tests” copied from ci.md](ci-job-envoy-infra-build.md#the-envoy-infra-module-its-workspace-and-its-live-tests)
[Source context for “The envoy-infra module, its workspace and its live tests” copied from ci.md](ci.md#the-envoy-infra-module-its-workspace-and-its-live-tests)

## The envoy-infra module, its workspace and its live tests

The one from envoy-infra-go (configuration arm64-natslive-infra, `--config=natslive`) runs the
natslive files of core, seed and gcp against real nats-server and Postgres, on testnats.Image,
testnats.HubImage and testpg.Image, with `--test_timeout=1500` (25 m), so a hung test prints the
dump that names it. The gcp natslive tests pull no image: they install helm, nats-server, the
config reloader and the exporter with `go install`, at the versions the clustered hub runs, and
render the bundled chart from the path in the hub's registration.
