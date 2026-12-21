#!/usr/bin/env bash
set -euo pipefail
out=${RUNNER_TEMP:?}/goose-receipt
mkdir -p "$out"
[[ $(uname -m) == aarch64 && ${RUNNER_ARCH:?} == ARM64 ]]
sudo -n sysctl -w kernel.apparmor_restrict_unprivileged_userns=0 || true
unshare --user --map-root-user true
bash .github/actions/setup-bazel/sandbox-rc.sh >> "$HOME/.bazelrc"
git rev-parse HEAD | tee "$out/source.txt"
printf 'host=%s\n' "$RUNNER_ARCH" | tee -a "$out/source.txt"

status=0
check() {
  local name=$1 verdict=0
  shift
  "$@" || verdict=$?
  printf '%s exit=%d\n' "$name" "$verdict" | tee -a "$out/integration.txt" >&2
  if ((verdict != 0)); then status=1; fi
}
check tests bazel test --config=ci --nocache_test_results --test_output=errors \
  --build_event_json_file="$out/integration-bep.json" \
  //packages/envoy/internal/dispatch/mergebot/runner:checks_inventory_test \
  //packages/envoy/internal/dispatch/mergebot/runner:compare_test \
  //.github/scripts:check_image_trigger_paths_test \
  //packages/daemon/internal/core/goose:gate_test //:gazelle_test
check image-triggers timeout 600s .github/scripts/check-image-trigger-paths.sh
check execution-inventory bazel run //tools/bazelci/cmd/ci-executed -- --workspace "$PWD" > "$out/execution.json"
check graph-inputs timeout 600s python3 .github/scripts/graph_inputs.py --execution "$out/execution.json"
exit "$status"
