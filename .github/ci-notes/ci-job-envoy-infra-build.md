# Notes for the envoy-infra-build targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from envoy-infra-build.
A value's own arithmetic stays beside the value.

[Source context for “The envoy-infra module, its workspace and its live tests” copied from ci.md](ci.md#the-envoy-infra-module-its-workspace-and-its-live-tests)

## The envoy-infra module, its workspace and its live tests

The pattern set from envoy-infra-build (configuration arm64-race-1800) holds every target of the
module under the race detector, its vets of the files behind the live-test tags (pulumilive,
natslive) among them, as linux and as darwin compile them; its unit tests start no container.
