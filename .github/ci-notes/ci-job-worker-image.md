# Notes for the worker-image targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from worker-image.
A value's own arithmetic stays beside the value.

## Why the worker-image job grants every scope the called workflow declares

GitHub refuses a run whose calling job grants less than the called workflow's jobs declare,
whatever their `if:`
(.github/ci-notes/release.md#why-the-worker-image-call-declares-every-scope-worker-imageyaml-names
says the same): its workflow-level block
(the build's packages: write, and the actions: read and checks: write of its ci-ok-report
step) and its `attest` job's id-token and attestations: write. A pull request run still skips
`attest` (its `if:` requires that `ci-ok-changes` does not say the run selects as a pull request), and, passing no
`attest_digest`, leaves it empty, so the build job runs.
