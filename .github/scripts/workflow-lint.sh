#!/usr/bin/env bash
# //:workflow_lint: actionlint over every workflow under .github/workflows, with the local actions
# they use as declared inputs and .github/actionlint.yaml as its configuration, and shellcheck over
# every inline run: body at warning severity, as the retired workflow-files.yaml ran them. The two
# tools are the releases .github/ci-tools.yaml pins (bazel/tools/defs.bzl's actionlint and
# shellcheck). Runs from the test's copy of its runfiles, where the workflows and actions sit at
# their repository paths.
set -euo pipefail
shopt -s nullglob

workflows=(.github/workflows/*.yaml .github/workflows/*.yml)
if ((${#workflows[@]} == 0)); then
  echo "workflow-lint: the test's inputs hold no workflow file under .github/workflows" >&2
  exit 1
fi
SHELLCHECK_OPTS=--severity=warning actionlint -config-file .github/actionlint.yaml \
  -shellcheck "$(command -v shellcheck)" -pyflakes= "${workflows[@]}"
echo "workflow-lint: $(actionlint -version | head -n 1), ${#workflows[@]} workflow files, no finding"
