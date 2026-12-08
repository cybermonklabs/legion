#!/usr/bin/env bash
# The lint job's own preparation, run from the head H this job checked out, in the order
# .github/workflows/ci-job-lint.yaml runs it. The `uses:` steps (Setup Bun, setup-go,
# install-mise and the go-notices restore) are the workflow's, with that file's pins and inputs;
# this script holds them to that file, then runs each `run:` step's script as that file writes it
# (workflow-step.py reads it out of the file at H).
#
#   prepare-lint.sh before-go   bun.lock check is not part of it; the base fetch, the mode and
#                               the blob step, after Setup Bun and `bun install --frozen-lockfile`
#   prepare-lint.sh modules     the module step, after setup-go, install-mise and the restore
#
# The comparison base is M, the main commit H merges. The lint job runs on GitHub's merge commit of
# the pull request, whose first parent is the base; this job checks H out, so the base step runs
# its merge-group branch with BASE=M, which runs the same fetch command the lint job's
# pull-request branch runs: `git fetch --no-tags --depth=1 --filter=blob:none origin <base>`. The
# mode step then runs on the merge commit GitHub would make (lib.sh's with_pr_merge: H's tree, M
# and H its parents), so the real mode script reads the pull request's change from M, not H's
# last commit alone; HEAD is H again, at the same tree, before any later step or task.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/proof-pr7766/lib.sh
. "$here/lib.sh"
lint=.github/workflows/ci-job-lint.yaml
H=${PROOF_H:?} M=${PROOF_M:?}
out=${PROOF_OUT_ROOT:?}/preparation
mkdir -p "$out"

[ "$(git rev-parse HEAD)" = "$H" ] || { echo "::error::the checkout is $(git rev-parse HEAD), not H $H"; exit 1; }

# run_step <step name> <log name> [VAR=value...]: the step's script from H's lint file, run as
# GitHub runs a bash step (`bash --noprofile --norc -eo pipefail`), its text and output kept.
run_step() {
  local name=$1 log=$2 script
  shift 2
  script="$out/$log.sh"
  python3 "$here/workflow-step.py" "$lint" "$name" >"$script"
  echo "::group::lint step at H: $name"
  cat "$script"
  echo "--- its output:"
  env "$@" bash --noprofile --norc -eo pipefail "$script" 2>&1 | tee "$out/$log.raw.log" | strip_ansi | tee "$out/$log.log"
  echo "::endgroup::"
}

case ${1:?before-go or modules} in
  before-go)
    # The `uses:` steps this job runs in place of the file's own: each line must stand in H's lint
    # file as the workflow writes it, so the workflow's copy cannot drift from what lint runs.
    for line in \
      'uses: ./.github/actions/setup-bun' \
      'uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0' \
      'go-version-file: packages/daemon/go.mod' \
      'go-download-base-url: https://go.dev/dl' \
      'uses: ./.github/actions/install-mise' \
      'tools: locked' \
      'uses: actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9 # v6.1.0' \
      'key: go-notices-${{ runner.arch }}-${{ runner.os }}-go${{ steps.setup-go.outputs.go-version }}' \
      "restore-keys: \${{ format('go-notices-{0}-{1}-', runner.arch, runner.os) }}" \
      "MISE_TASK_CACHE: 'off'" \
      "MISE_TASK_RUN_AUTO_INSTALL: 'false'" \
      "GIT_NO_LAZY_FETCH: '1'" \
      'mise run --continue-on-error ci:lint' \
      'mise run --continue-on-error ci:lint-go'; do
      grep -F -q -- "$line" "$lint" || { echo "::error::H's $lint no longer holds: $line; the proof's copy of the lint job is stale"; exit 1; }
    done
    # Hold the order and step-local environment, not merely the presence of each line.
    python3 - "$lint" <<'PY'
import re, sys
text = open(sys.argv[1]).read()
steps = re.split(r"(?m)^      - ", text)[1:]
def step(marker):
    found = [s for s in steps if marker in s]
    assert len(found) == 1, (marker, len(found))
    return found[0]
markers = [
    "uses: actions/setup-go@",
    "uses: ./.github/actions/install-mise",
    "name: Run the lint tasks\n",
    "uses: actions/cache/restore@",
    "name: Prepare the Dispatch boundary check's module dependencies\n",
    "name: Run the Go-filtered lint tasks\n",
]
positions = [steps.index(step(marker)) for marker in markers]
assert positions == sorted(positions), positions
ordinary, filtered = step(markers[2]), step(markers[5])
for body in (ordinary, filtered):
    for setting in ("MISE_TASK_CACHE: 'off'", "MISE_TASK_RUN_AUTO_INSTALL: 'false'",
                    "GIT_NO_LAZY_FETCH: '1'",
                    "MISE_AFFECTED_BASE: ${{ steps.lint-base.outputs.base }}"):
        assert setting in body, (setting, body)
assert "DISPATCH_MODULES_MODE:" not in ordinary
assert "DISPATCH_MODULES_MODE: ${{ steps.dispatch-modules-mode.outputs.mode }}" in filtered
for marker in (markers[3], markers[4], markers[5]):
    assert "inputs.changes-result != 'success' || inputs.go_notices == 'true'" in step(marker)
assert "inputs.go_notices" not in ordinary
for setting in ("go-version-file: packages/daemon/go.mod", "go-download-base-url: https://go.dev/dl",
                "token: ''", "cache: false"):
    assert setting in step(markers[0]), setting
assert "tools: locked" in step(markers[1])
for path in ("~/go/pkg/mod", "~/.cache/go-build", "~/.cache/legion"):
    assert path in step(markers[3]), path
print("H's lint order: setup-go, install-mise, ci:lint, restore, modules, ci:lint-go")
print("DISPATCH_MODULES_MODE belongs only to the Go-filtered mise step")
PY
    python3 "$here/workflow-step.py" "$lint" "Run the lint tasks" >"$out/ci-lint.sh"
    python3 "$here/workflow-step.py" "$lint" "Run the Go-filtered lint tasks" >"$out/ci-lint-go.sh"
    grep -F -x -q '.github/scripts/harness-pool.sh start ci-lint mise run --continue-on-error ci:lint' "$out/ci-lint.sh"
    grep -F -x -q '.github/scripts/harness-pool.sh start ci-lint-go mise run --continue-on-error ci:lint-go' "$out/ci-lint-go.sh"
    run_step "Install dependencies" bun-install
    rm -f "$out/base.output" "$out/mode.output"
    run_step "Fetch the base commit the daemon API contract check and mise tasks read" base-fetch \
      GITHUB_EVENT_NAME=merge_group BASE="$M" GITHUB_OUTPUT="$out/base.output"
    grep -x -q "base=$M" "$out/base.output" || { echo "::error::the base step wrote $(cat "$out/base.output"), not base=$M"; exit 1; }
    with_pr_merge "$H" run_step "Choose the Dispatch module check mode" mode GITHUB_OUTPUT="$out/mode.output"
    [ "$(git rev-parse HEAD)" = "$H" ] || { echo "::error::HEAD is $(git rev-parse HEAD) after the mode step, not H"; exit 1; }
    grep -F -q "change from $M, the first parent of " "$out/mode.log" || { echo "::error::the mode script did not read the change from M"; exit 1; }
    mode=$(sed -n 's/^mode=//p' "$out/mode.output")
    case $mode in
      check | "check --exact") ;;
      *) echo "::error::the mode step wrote '$mode'"; exit 1 ;;
    esac
    run_step "Prepare the comparison base's file classes" blob GITHUB_EVENT_NAME=pull_request BASE="$M"
    git cat-file -e "$M:.gitattributes"
    {
      echo "mode=$mode"
      echo "base=$M"
    } >>"$GITHUB_OUTPUT"
    echo "H=$H M=$M DISPATCH_MODULES_MODE=$mode"
    echo "partial clone: remote.origin.promisor=$(git config --get remote.origin.promisor || echo unset), filter=$(git config --get remote.origin.partialclonefilter || echo unset), shallow=$(git rev-parse --is-shallow-repository)"
    ;;
  modules)
    run_step "Prepare the Dispatch boundary check's module dependencies" modules
    ;;
  *)
    echo "::error::prepare-lint.sh takes before-go or modules"
    exit 1
    ;;
esac
