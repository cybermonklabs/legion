#!/usr/bin/env bash
# What this runner holds after the twenty-eight corrupted payloads: crane, changie, gotestsum, jj,
# helm, golangci-lint, ShellCheck, actionlint and Conftest answer the versions their rows pin, the
# jj on PATH is held to that row's own digest, and neither the bun nor the bunx a refusal took
# away is back, so not one of those payloads was installed.
#
# Who runs it: the step "Print what every tool answers now" of
# .github/workflows/ci-job-tool-fallback.yaml's tool-fallback job;
# .github/ci-notes/ci-job-tool-fallback.md#what-this-runner-holds-after-the-twenty-eight-refusals
# says what each install left behind and why. It takes no argument. That job checks this
# repository out in its first step, above every step below it, so this script, the helper it
# sources and the rig it runs are all in the checkout when the step runs.
#
# Run from the repository root: .github/scripts/tool-fallback-final-state.sh
# CI runs it in ci-job-tool-fallback.yaml's tool-fallback job, at the step "Print what every tool
# answers now".
set -euo pipefail

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
proof=.github/scripts/ci-tools-proof.sh
wrong=""
"$proof" version-answers crane "$(crane version)" || wrong="$wrong crane"
"$proof" version-answers changie "$(changie --version)" || wrong="$wrong changie"
"$proof" version-answers gotestsum "$(gotestsum --version)" || wrong="$wrong gotestsum"
"$proof" version-answers jj "$(jj --version)" || wrong="$wrong jj"
ci_tools_verify jj "$HOME/.local/bin/jj" "the tool this job leaves on the runner" || wrong="$wrong jj"
"$proof" version-answers helm "$(helm version --short)" || wrong="$wrong helm"
# The four tools mise installed are run through mise with the spec the rig builds from each row,
# as .github/scripts/tool-fallback-installed-versions.sh runs them, and for its reason.
golangci_lint=$("$proof" mise-spec golangci-lint)
"$proof" version-answers golangci-lint "$(mise x "$golangci_lint" -- golangci-lint version)" ||
  wrong="$wrong golangci-lint"
shellcheck=$("$proof" mise-spec shellcheck)
"$proof" version-answers shellcheck "$(mise x "$shellcheck" -- shellcheck --version | sed -n 's/^version: //p')" ||
  wrong="$wrong shellcheck"
actionlint=$("$proof" mise-spec actionlint)
"$proof" version-answers actionlint "$(mise x "$actionlint" -- actionlint -version | sed -n 1p)" ||
  wrong="$wrong actionlint"
conftest=$("$proof" mise-spec conftest)
"$proof" version-answers conftest "$(mise x "$conftest" -- conftest --version | sed -n 's/^Conftest: //p')" ||
  wrong="$wrong conftest"
for taken in "$HOME/.bun/bin/bun" "$HOME/.bun/bin/bunx"; do
  if [ -e "$taken" ]; then
    echo "::error::$taken is still here, and no case of this job may leave one: the bun-primary case's refusal takes the binary it refused away, and the bun-second-source case's refusal writes none in its place, so a bun here is a refused binary on the PATH of every later step" >&2
    wrong="$wrong $taken"
  else
    echo "$taken is gone: the bun-primary case's refusal took it away, the case after it took the pair away again before its own install, and that case refused the corrupted package before it wrote anything there"
  fi
done
if [ -n "$wrong" ]; then
  echo "::error::$wrong is not what this job must leave on this runner, so one of the twenty-eight refusals did not hold; the lines above say which reading was wrong" >&2
  exit 1
fi
echo "every tool on this runner is its row's pinned bytes and the refused bun is gone: not one of the twenty-eight corrupted payloads was installed"
