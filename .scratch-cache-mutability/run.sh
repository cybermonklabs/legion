#!/usr/bin/env bash
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true ]]
: "${GITHUB_WORKSPACE:?Run only in the authorized GitHub job}"
: "${RUNNER_TEMP:?Run only in the authorized GitHub job}"
: "${PROBE_ARTIFACTS:?Set the absolute evidence directory}"
[[ $PROBE_ARTIFACTS == /* && $RUNNER_TEMP == /* ]]

readonly expected_parent=384a787b77aa22c32061a83478634507fa23fa8a
readonly expected_bazel_digest=bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
script_dir=$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")
mkdir -p "$PROBE_ARTIFACTS/provenance" "$PROBE_ARTIFACTS/harness"
cp "$script_dir/run.sh" "$script_dir/probe.py" "$script_dir/lifecycle.py" "$PROBE_ARTIFACTS/harness/"
cp -a "$script_dir/lifecycle" "$PROBE_ARTIFACTS/harness/lifecycle"
cp "$GITHUB_WORKSPACE/.github/workflows/cache-mutability-probe.yaml" "$PROBE_ARTIFACTS/provenance/workflow.yaml"

parents=$(git -C "$GITHUB_WORKSPACE" show -s --format=%P HEAD)
[[ $parents == "$expected_parent" ]]
head=$(git -C "$GITHUB_WORKSPACE" rev-parse HEAD)
[[ $head == "${GITHUB_SHA:?Missing GitHub event commit}" ]]
git -C "$GITHUB_WORKSPACE" diff --name-status "$expected_parent" "$head" > "$PROBE_ARTIFACTS/provenance/changes.txt"
printf '%s\n' \
  $'A\t.github/workflows/cache-mutability-probe.yaml' \
  $'A\t.scratch-cache-mutability/lifecycle.py' \
  $'A\t.scratch-cache-mutability/lifecycle/analyze_external.py' \
  $'A\t.scratch-cache-mutability/lifecycle/external_sampler.py' \
  $'A\t.scratch-cache-mutability/lifecycle/old_test_launcher.py' \
  $'A\t.scratch-cache-mutability/lifecycle/test_launcher.py' \
  $'A\t.scratch-cache-mutability/lifecycle/validate_fixture.py' \
  $'A\t.scratch-cache-mutability/probe.py' \
  $'A\t.scratch-cache-mutability/run.sh' > "$PROBE_ARTIFACTS/provenance/expected-changes.txt"
diff -u "$PROBE_ARTIFACTS/provenance/expected-changes.txt" "$PROBE_ARTIFACTS/provenance/changes.txt"
[[ -z $(git -C "$GITHUB_WORKSPACE" status --porcelain --untracked-files=normal) ]]
printf 'source_revision=%s\ncarrier=%s\nparents=%s\nref=%s\nrun=%s\nattempt=%s\n' \
  "$expected_parent" "$head" "$parents" "${GITHUB_REF:-}" "${GITHUB_RUN_ID:-}" "${GITHUB_RUN_ATTEMPT:-}" \
  > "$PROBE_ARTIFACTS/provenance/revisions.txt"
sha256sum "$GITHUB_WORKSPACE/.github/actions/setup-bazel/action.yml" \
  "$GITHUB_WORKSPACE/.github/scripts/ci-tools.sh" "$GITHUB_WORKSPACE/.github/ci-tools.yaml" \
  "$GITHUB_WORKSPACE/.bazelversion" "$script_dir/run.sh" "$script_dir/probe.py" \
  "$script_dir/lifecycle.py" "$script_dir/lifecycle/"*.py \
  > "$PROBE_ARTIFACTS/provenance/source-hashes.txt"
uname -a > "$PROBE_ARTIFACTS/provenance/kernel.txt"
id > "$PROBE_ARTIFACTS/provenance/identity.txt"

# shellcheck source=.github/scripts/ci-tools.sh
source "$GITHUB_WORKSPACE/.github/scripts/ci-tools.sh"
[[ $(ci_tools_field bazel version) == 8.9.0 ]]
[[ $(tr -d '[:space:]' < "$GITHUB_WORKSPACE/.bazelversion") == 8.9.0 ]]
[[ $(ci_tools_digest bazel) == "$expected_bazel_digest" ]]
acquisition=$(mktemp -d "$RUNNER_TEMP/cache-probe-tools.XXXXXX")
ci_tools_fetch bazel "$acquisition/bazel" 2>&1 | tee "$PROBE_ARTIFACTS/provenance/acquisition.log"
chmod 755 "$acquisition/bazel"
sha256sum "$acquisition/bazel" > "$PROBE_ARTIFACTS/provenance/bazel-sha256.txt"

owner=$(mktemp -d "$RUNNER_TEMP/cache-probe.XXXXXX")
printf '%s\n' "$owner/probe" > "$PROBE_ARTIFACTS/provenance/probe-root.txt"
export PYTHONDONTWRITEBYTECODE=1
mechanism_rc=0
python3 "$script_dir/probe.py" run "$owner/probe" "$acquisition/bazel" "$PROBE_ARTIFACTS" || mechanism_rc=$?
lifecycle_work=$(mktemp -d "$RUNNER_TEMP/lc.XXXXXX")
lifecycle_rc=0
python3 "$script_dir/lifecycle.py" "$PROBE_ARTIFACTS/probe/tools.json" "$lifecycle_work" "$PROBE_ARTIFACTS" || lifecycle_rc=$?
printf 'mechanism_exit=%s\nlifecycle_exit=%s\n' "$mechanism_rc" "$lifecycle_rc" \
  > "$PROBE_ARTIFACTS/provenance/route-exits.txt"
if [[ $mechanism_rc != 0 ]]; then exit "$mechanism_rc"; fi
exit "$lifecycle_rc"
