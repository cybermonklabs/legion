#!/usr/bin/env bash
set -euo pipefail

out=${RUNNER_TEMP:?}/goose-receipt
mkdir -p "$out"
label=//packages/daemon/internal/core/goose:gate_test
project=packages/daemon/internal/core/goose
[[ $(uname -m) == aarch64 && ${RUNNER_ARCH:?} == ARM64 ]]

# The standard setup action skips sandbox setup when restores are off. Apply the
# very same CI sandbox setup without warming either cache or the Bazel server.
sudo -n sysctl -w kernel.apparmor_restrict_unprivileged_userns=0 || true
unshare --user --map-root-user true
bash .github/actions/setup-bazel/sandbox-rc.sh >> "$HOME/.bazelrc"

cold=$(mktemp -d "$RUNNER_TEMP/goose-cold.XXXXXX")
[[ ! -e "$cold/output" && ! -e "$cold/repository-cache" ]]
commit=$(git rev-parse HEAD)
. /etc/os-release
[[ $ID == ubuntu && $VERSION_ID == 24.04 ]]
{
  printf 'source_sha=%s\n' "$commit"
  printf 'runner=%s arch=%s kernel=%s image=%s image_version=%s\n' "$PRETTY_NAME" "$RUNNER_ARCH" "$(uname -sr)" "${ImageOS-}" "${ImageVersion-}"
  printf 'output_base=%s (absent before test)\n' "$cold/output"
  printf 'repository_cache=%s (absent before test)\n' "$cold/repository-cache"
  printf '%s\n' 'remote_cache=off disk_cache=off cached_test_results=off'
} | tee "$out/environment.txt"

bazel_args=(--config=ci "--repository_cache=$cold/repository-cache" --remote_cache= --disk_cache=)
start=$(date +%s%N)
status=0
bazel --output_base="$cold/output" test "${bazel_args[@]}" --noremote_accept_cached \
  --noremote_upload_local_results --nocache_test_results --announce_rc \
  --build_event_json_file="$out/bep.json" --test_output=all "$label" || status=$?
finish=$(date +%s%N)
elapsed_ms=$(((finish - start) / 1000000))
printf 'cold_bazel_test_elapsed_ms=%s exit=%s\n' "$elapsed_ms" "$status" | tee "$out/time.txt"
[[ $status == 0 ]]
[[ $elapsed_ms -le 300000 ]]
jq -es --arg label "$label" '
  [.[] | select(.id.testResult.label == $label)] as $results
  | [$results[] | select(.testResult.status != "PASSED" or .testResult.cachedLocally == true or .testResult.executionInfo.cachedRemotely == true)] as $invalid
  | ($results | length) == 1 and ($invalid | length) == 0
' "$out/bep.json"

paths=("$project/Legion/Code" "$project/Legion/GeneratedProof")
bazel --output_base="$cold/output" run "${bazel_args[@]}" "//$project:update"
git diff --exit-code -- "${paths[@]}"
git diff --cached --exit-code -- "${paths[@]}"
[[ -z $(git ls-files --others --exclude-standard -- "${paths[@]}") ]]
printf '%s\n' 'bazel run update left both generated trees unchanged (including untracked files)' | tee "$out/update.txt"
cat "$out/environment.txt" "$out/time.txt" "$out/update.txt" >> "$GITHUB_STEP_SUMMARY"
