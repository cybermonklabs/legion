#!/usr/bin/env bash
set -euo pipefail

out=${RUNNER_TEMP:?}/goose-receipt
mkdir -p "$out"
label=//packages/daemon/internal/core/goose:gate_test
project=packages/daemon/internal/core/goose
[[ $(uname -m) == aarch64 && ${RUNNER_ARCH:?} == ARM64 ]]

# This only diagnoses the pre-pin tree in the disposable checkout. It is not
# a final receipt and must never commit the earlier published blob.
if [[ ${GOOSE_RECEIPT_MODE:?} == cold-preview ]]; then
  # shellcheck source=packages/daemon/internal/core/goose/archive-inputs.sh
  source "$project/archive-inputs.sh"
  expected=e2604844d3dd659547727a80bef88304928c328ddfc93fee96827d7d5717adb0
  [[ $(goose_input_digest) == "$expected" ]]
  jq -e --arg inputs "$expected" '
    if .archives != {} then error("preview requires an unpinned lock")
    else .archives["linux/arm64"] = {
      sha256: "2f04bfae0f1293f6df5bdc88b56291aa0411c794dd5dd055449ee9378d8b87a0",
      inputs_sha256: $inputs
    } end
  ' "$goose_lock" > "$out/preview-lock.json"
  cp "$out/preview-lock.json" "$goose_lock"
fi

# The standard setup action skips sandbox setup when restores are off. Apply the
# very same CI sandbox setup without warming either cache or the Bazel server.
sudo -n sysctl -w kernel.apparmor_restrict_unprivileged_userns=0 || true
unshare --user --map-root-user true
bash .github/actions/setup-bazel/sandbox-rc.sh >> "$HOME/.bazelrc"

cold=$(mktemp -d "$RUNNER_TEMP/goose-cold.XXXXXX")
[[ ! -e "$cold/user" && ! -e "$cold/output" && ! -e "$cold/repository-cache" ]]
commit=$(git rev-parse HEAD)
. /etc/os-release
[[ $ID == ubuntu && $VERSION_ID == 24.04 ]]
{
  printf 'source_sha=%s\n' "$commit"
  printf 'mode=%s\n' "$GOOSE_RECEIPT_MODE"
  printf 'runner=%s arch=%s kernel=%s image=%s image_version=%s\n' "$PRETTY_NAME" "$RUNNER_ARCH" "$(uname -sr)" "${ImageOS-}" "${ImageVersion-}"
  printf 'output_user_root=%s (absent before test)\n' "$cold/user"
  printf 'output_base=%s (absent before test)\n' "$cold/output"
  printf 'repository_cache=%s (absent before test)\n' "$cold/repository-cache"
  printf '%s\n' 'remote_cache=off disk_cache=off cached_test_results=off'
} | tee "$out/environment.txt"

bazel_startup=(--output_user_root="$cold/user" --output_base="$cold/output")
bazel_args=(--config=ci "--repository_cache=$cold/repository-cache" --remote_cache= --disk_cache=)
start=$(date -u +%s%N)
status=0
bazel "${bazel_startup[@]}" test "${bazel_args[@]}" --noremote_accept_cached \
  --noremote_upload_local_results --nocache_test_results --announce_rc \
  --build_event_json_file="$out/bep.json" --test_output=all "$label" || status=$?
finish=$(date -u +%s%N)
elapsed_ns=$((finish - start))
printf 'cold_bazel_test_elapsed_ns=%s exit=%s\n' "$elapsed_ns" "$status" | tee "$out/time.txt"
[[ $status == 0 ]]
[[ $elapsed_ns -le 300000000000 ]]
jq -es --arg label "$label" '
  [.[] | select(.id.testResult.label == $label)] as $results
  | [$results[] | select(.testResult.status != "PASSED" or .testResult.cachedLocally == true or .testResult.executionInfo.cachedRemotely == true)] as $invalid
  | ($results | length) == 1 and ($invalid | length) == 0
' "$out/bep.json"

paths=("$project/Legion/Code" "$project/Legion/GeneratedProof")
bazel "${bazel_startup[@]}" run "${bazel_args[@]}" "//$project:update"
git diff --exit-code -- "${paths[@]}"
git diff --cached --exit-code -- "${paths[@]}"
[[ -z $(git ls-files --others -- "${paths[@]}") ]]
printf '%s\n' 'bazel run update left both generated trees unchanged (including untracked files)' | tee "$out/update.txt"
cat "$out/environment.txt" "$out/time.txt" "$out/update.txt" >> "$GITHUB_STEP_SUMMARY"
if [[ $GOOSE_RECEIPT_MODE == cold ]]; then
  bazel "${bazel_startup[@]}" test "${bazel_args[@]}" \
    --noremote_accept_cached --noremote_upload_local_results --nocache_test_results \
    --build_event_json_file="$out/ci-checks-bep.json" //:gazelle_test //.github/scripts:ci_route_test
fi
