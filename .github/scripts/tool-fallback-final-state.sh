#!/usr/bin/env bash
# What remains after the thirty-two corrupted-payload refusals: the installed tools still
# answer their pinned versions, jv still applies a schema, and jj still matches its digest.
# Neither the refused bun nor its bunx link may remain.
#
# Who runs it: the step "Print what every tool answers now" of
# .github/workflows/ci-job-tool-fallback.yaml's tool-fallback job;
# .github/ci-notes/ci-job-tool-fallback.md#what-this-runner-holds-after-the-thirty-two-refusals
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
# Keep the version command's status as well as its text, without ending the later readings.
answer=$(crane version) &&
  "$proof" version-answers crane "$answer" || wrong="$wrong crane"
answer=$(changie --version) &&
  "$proof" version-answers changie "$answer" || wrong="$wrong changie"
answer=$(gotestsum --version) &&
  "$proof" version-answers gotestsum "$answer" || wrong="$wrong gotestsum"
answer=$(jj --version) &&
  "$proof" version-answers jj "$answer" || wrong="$wrong jj"
ci_tools_verify jj "$HOME/.local/bin/jj" "the tool this job leaves on the runner" || wrong="$wrong jj"
answer=$(helm version --short) &&
  "$proof" version-answers helm "$answer" || wrong="$wrong helm"
# Standard offline, installed-only lookup handles native and mise-linked layouts.
# Unlike mise exec, where refuses an unprepared spec without installing it.
installed_path() {
  local spec
  spec=$("$proof" mise-spec "$1") || return 1
  MISE_OFFLINE=1 mise where "$spec" > /dev/null || return 1
  MISE_OFFLINE=1 mise which --tool "$spec" "$1"
}
if golangci_lint=$(installed_path golangci-lint); then
  answer=$("$golangci_lint" version) &&
    "$proof" version-answers golangci-lint "$answer" ||
    wrong="$wrong golangci-lint"
else
  wrong="$wrong golangci-lint"
fi
if shellcheck=$(installed_path shellcheck); then
  answer=$("$shellcheck" --version | sed -n 's/^version: //p') &&
    "$proof" version-answers shellcheck "$answer" ||
    wrong="$wrong shellcheck"
else
  wrong="$wrong shellcheck"
fi
if actionlint=$(installed_path actionlint); then
  answer=$("$actionlint" -version | sed -n 1p) &&
    "$proof" version-answers actionlint "$answer" ||
    wrong="$wrong actionlint"
else
  wrong="$wrong actionlint"
fi
if conftest=$(installed_path conftest); then
  answer=$("$conftest" --version | sed -n 's/^Conftest: //p') &&
    "$proof" version-answers conftest "$answer" ||
    wrong="$wrong conftest"
else
  wrong="$wrong conftest"
fi
if oras=$(installed_path oras); then
  answer=$("$oras" version | sed -n 's/^Version: *//p') &&
    "$proof" version-answers oras "$answer" ||
    wrong="$wrong oras"
else
  wrong="$wrong oras"
fi
# jv prints no release version, so it is read by what it does, as
# .github/scripts/tool-fallback-installed-versions.sh reads it: it passes an instance a schema
# allows and refuses one that schema does not.
if jv=$(installed_path jv); then
  smoke=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/jv-smoke.XXXXXX")
  printf '{"required":["name"]}\n' > "$smoke/schema.json"
  printf '{"name":"jv"}\n' > "$smoke/allowed.json"
  printf '{}\n' > "$smoke/refused.json"
  if ! "$jv" "$smoke/schema.json" "$smoke/allowed.json" ||
    "$jv" "$smoke/schema.json" "$smoke/refused.json"; then
    echo "::error::jv, found through mise's installed lookup, did not both pass an instance its schema allows and refuse one it does not; jv's own lines above say what it answered" >&2
    wrong="$wrong jv"
  fi
  rm -rf -- "$smoke"
else
  wrong="$wrong jv"
fi
for taken in "$HOME/.bun/bin/bun" "$HOME/.bun/bin/bunx"; do
  if [ -e "$taken" ] || [ -L "$taken" ]; then
    echo "::error::$taken is still here, and no case of this job may leave one: the bun-primary case's refusal takes the binary it refused away, and the bun-second-source case's refusal writes none in its place, so a bun here is a refused binary on the PATH of every later step" >&2
    wrong="$wrong $taken"
  else
    echo "$taken is gone: the bun-primary case's refusal took it away, the case after it took the pair away again before its own install, and that case refused the corrupted package before it wrote anything there"
  fi
done
if [ -n "$wrong" ]; then
  echo "::error::$wrong is not the required final state after the thirty-two refusals; the lines above name each failed reading" >&2
  exit 1
fi
echo "the installed tools pass their final readings and the refused bun is gone after all thirty-two corrupted-payload cases"
