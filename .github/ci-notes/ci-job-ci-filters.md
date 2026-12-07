# Notes for the ci-filters targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from ci-filters.
A value's own arithmetic stays beside the value.

## The four checks the ci-filters job runs

Runs four workflow and repository checks as Bazel targets of the configuration arm64-actionlint,
whose pattern set comes from ci-filters/ci-filters:

- `.github/scripts/check-workflow-files.sh` (rules 1 to 19, including `.github/scripts/ci_workflow_rules.py`),
  holding every workflow file to 64,000 bytes, valid YAML, and the router, cache, merge-group,
  `ci-ok`, browser-binaries and CI-results rules; `.github/workflows/workflow-files.yaml` runs it
  a second time in a file small enough to start when `ci.yaml` is too large to.
- `actionlint` 1.7.12 (with `.github/actionlint.yaml` and ShellCheck at warning severity).
- `.github/scripts/testcontainers_links.py`, listing the commands and self-starting test binaries
  of the daemon and envoy modules so none links `testcontainers-go`.
- `.github/scripts/check-workflow-secrets.py`, holding every workflow a pull request can change to
  naming no stored secret.
