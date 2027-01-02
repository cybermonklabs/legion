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
lint=(env SHELLCHECK_OPTS=--severity=warning actionlint -config-file .github/actionlint.yaml
  -shellcheck "$(command -v shellcheck)" -pyflakes=)
other_workflows=()
for workflow in "${workflows[@]}"; do
  if [[ $workflow == .github/workflows/ci.yaml || $workflow == .github/workflows/main-cache.yaml ||
        $workflow == .github/workflows/test-target-run.yaml ]]; then
    sed -E 's/^      - (wait|cancel): [a-z0-9-]+$/      - run: ":"/' "$workflow" |
      "${lint[@]}" -stdin-filename "$workflow" -
  else
    other_workflows+=("$workflow")
  fi
done
if ((${#other_workflows[@]} > 0)); then
  "${lint[@]}" "${other_workflows[@]}"
fi
# A step can run a script of .github/scripts/ci-steps in place of a run: block. ShellCheck reads
# each one with the options that actionlint 1.7.12 gives a run: block of shell bash.
step_scripts=(.github/scripts/ci-steps/*.sh)
for script in "${step_scripts[@]}"; do
  SHELLCHECK_OPTS=--severity=warning shellcheck --norc -x --shell bash \
    -e SC1091,SC2194,SC2050,SC2153,SC2154,SC2157,SC2043 "$script"
done
echo "workflow-lint: $(actionlint -version | head -n 1), ${#workflows[@]} workflow files, ${#step_scripts[@]} step scripts, no finding"
