# Notes for the envoy-infra-build job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)
[Source context for “The envoy-infra module, its own workspace and its live tests” copied from ci.md](ci.md#the-envoy-infra-module-its-own-workspace-and-its-live-tests)

The derivations and the history of the `envoy-infra-build` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## The envoy-infra module, its own workspace and its live tests
envoy-infra-build checks the module's format, vets it, the files behind the live-test tags
(pulumilive, natslive) included, as linux and as darwin compile them, and runs its unit tests
under the race detector: builds, vets and fast tests, which a pull request runs (3.0 minutes).
The unit tests start no container. 
