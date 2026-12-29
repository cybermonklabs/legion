#!/usr/bin/env bash
# Bazel supplies the pinned actionlint and ShellCheck binaries. The workflow and action paths
# resolve relative to the test's runfiles, so actionlint can read the local actions.
set -euo pipefail
shopt -s nullglob

workflows=(.github/workflows/*.yaml .github/workflows/*.yml)
if ((${#workflows[@]} == 0)); then
  echo "workflow-lint: the test's inputs hold no workflow file under .github/workflows" >&2
  exit 1
fi
env SHELLCHECK_OPTS=--severity=warning shellcheck --norc -x -e SC1091,SC2153,SC2154 \
  .github/scripts/ci-check-inventory.sh
lint=(env SHELLCHECK_OPTS=--severity=warning actionlint -config-file .github/actionlint.yaml
  -shellcheck "$(command -v shellcheck)" -pyflakes=)
other_workflows=()
for workflow in "${workflows[@]}"; do
  if [[ $workflow == .github/workflows/ci.yaml || $workflow == .github/workflows/main-cache.yaml ||
        $workflow == .github/workflows/test-target-run.yaml ]]; then
    sed 's/^      - wait: free-disk$/      - run: ":"/' "$workflow" |
      "${lint[@]}" -stdin-filename "$workflow" -
  else
    other_workflows+=("$workflow")
  fi
done
if ((${#other_workflows[@]} > 0)); then
  "${lint[@]}" "${other_workflows[@]}"
fi
echo "workflow-lint: $(actionlint -version | head -n 1), ${#workflows[@]} workflow files, no finding"
