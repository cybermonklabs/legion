#!/usr/bin/env bash
set -euo pipefail
: "${LEGION_BASE_SHA:?Missing CI comparison base}"
export LEGION_PROBE_COMPARISON_HELPER="$GITHUB_WORKSPACE/.github/scripts/ci-comparison.sh"
if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then
  LEGION_PROBE_COMPARISON_HELPER="$RUNNER_TEMP/main-comparison.sh"
fi
if [[ "$GITHUB_EVENT_NAME" != pull_request && ${LEGION_MAIN_COMPARISON:-} != true ]]; then
  exec bash bazel/check-inventory.sh
fi
scratch=$(mktemp -d "$RUNNER_TEMP/inventory-check.XXXXXXXX")
tree=$PWD
inventory_checkout=
comparison_bazel=${BAZEL:-}
comparison_target_bazel=${LEGION_TARGET_BAZEL:-}
checker_paths() {
  git ls-tree -rz --name-only "$1" -- bazel/ |
    awk -v RS='\0' -v ORS='\0' '/^bazel\/(.*\.(py|pyc|so)|(.+\/)?__init__\.[^/]+|(.+\/)?__pycache__\/[^/]+|(check|test)-inventory\.sh|change-base(-archive)?\.sh|casecap\/[^/]+\.cjs|casecap\/census\/[^/]+\.go)$/ && !/_test\.py$/'
}
checker_paths "$TESTED_SHA" > "$scratch/head-checkers"
checker_paths "$LEGION_BASE_SHA" > "$scratch/trusted-checkers"
LC_ALL=C sort -zu -- "$scratch/head-checkers" "$scratch/trusted-checkers" > "$scratch/checkers"
if [[ "$GITHUB_EVENT_NAME" == pull_request ]]; then
  tree=$scratch/source
  inventory_checkout=$tree
  git worktree add --quiet --detach "$tree" "$TESTED_SHA"
  trap 'git worktree remove --force "$tree"' EXIT
  while IFS= read -r -d '' path; do
    parent="$tree/${path%/*}"
    if [[ "$(realpath -m -- "$parent")" != "$parent" ]]; then
      printf '::error::The inventory checker path %s has a symlink parent.\n' "$path"
      exit 1
    fi
    rm -f -- "$tree/$path"
  done < "$scratch/checkers"
  tar -C "$GITHUB_WORKSPACE" --null -T "$scratch/trusted-checkers" -cf - | tar -xf - -C "$tree"
  # Both the current and historical Bun checker load this compiler as executable JavaScript.
  cat > "$scratch/inventory-bazel" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  'build //bazel/bun:typescript'|'info bazel-bin')
    cd "$GITHUB_WORKSPACE"
    exec "$LEGION_TARGET_BAZEL" "$@"
    ;;
esac
exec "$LEGION_INVENTORY_BAZEL" "$@"
SH
  inventory_bazel=$scratch/inventory-bazel
  chmod +x "$inventory_bazel"
  if [[ -f "$GITHUB_WORKSPACE/.github/scripts/ci-comparison.sh" ]]; then
    source "$GITHUB_WORKSPACE/.github/scripts/ci-comparison.sh"
  fi
else
  # Use the installed Bazel binary directly so worktree pins cannot redirect Bazelisk.
  pinned_bazel=${BAZELISK_HOME:-}/downloads/sha256/${BAZELISK_VERIFY_SHA256:-}/bin/bazel
  comparison_bazel=${BAZEL:-$pinned_bazel}
  comparison_target_bazel=${LEGION_TARGET_BAZEL:-$pinned_bazel}
  inventory_bazel=$comparison_bazel
  source "$RUNNER_TEMP/main-comparison.sh"
fi
if [[ ${LEGION_REQUIRED_RECOVERY:-} != true ]] && declare -F ci_comparison_matches > /dev/null &&
   BAZEL="$comparison_bazel" LEGION_TARGET_BAZEL="$comparison_target_bazel" ci_comparison_matches; then
  git diff --no-renames --name-only -z "$LEGION_BASE_SHA" "$TESTED_SHA" -- bazel/ |
    LC_ALL=C sort -zu > "$scratch/changed"
  LC_ALL=C comm -z -12 "$scratch/changed" "$scratch/checkers" > "$scratch/changed-checkers"
  shared=unread
  if [[ ! -s "$scratch/changed-checkers" ]]; then
    shared=$(python3 "$GITHUB_WORKSPACE/.github/scripts/ci-selection-inputs.py" shared "$LEGION_BASE_SHA" "$TESTED_SHA") ||
      shared=unread
  fi
  if [[ -z $shared ]]; then
    export BAZEL=$comparison_bazel LEGION_TARGET_BAZEL=$comparison_target_bazel
    if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then ci_comparison_verify_bazel; fi
    if [[ "$GITHUB_EVENT_NAME" == push ]]; then
      printf 'BAZEL=%s\nLEGION_TARGET_BAZEL=%s\n' "$BAZEL" "$LEGION_TARGET_BAZEL" >> "$GITHUB_ENV"
    fi
    # The comparison EXIT trap uses this path to remove a temporary inventory worktree.
    # shellcheck disable=SC2034
    comparison_inventory_tree=$inventory_checkout
    ci_comparison_traps
    capture_status=0
    ci_comparison_capture || capture_status=$?
    case $capture_status in
      0)
        if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then ci_comparison_verify_bazel; fi
        ci_comparison_run env BAZEL="$inventory_bazel" LEGION_INVENTORY_BAZEL="$BAZEL" \
          bash -c 'cd -- "$1" && exec bash bazel/check-inventory.sh --base-rules "$2"' \
          inventory "$tree" "$LEGION_CI_COMPARISON/rules"
        # The comparison EXIT trap preserves the server for the selection step.
        # shellcheck disable=SC2034
        keep_comparison=true
        exit 0
        ;;
      7 | 75) ci_comparison_close || exit "$capture_status" ;;
      *) exit "$capture_status" ;;
    esac
  fi
fi
if [[ "$GITHUB_EVENT_NAME" != pull_request ]]; then
  if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then
    BAZEL="$comparison_bazel" LEGION_TARGET_BAZEL="$comparison_target_bazel" ci_comparison_verify_bazel
  fi
  exec bash bazel/check-inventory.sh
fi
(
  cd "$tree"
  export LEGION_INVENTORY_BAZEL="$BAZEL"
  export BAZEL="$scratch/inventory-bazel"
  exec bash bazel/check-inventory.sh
)
if [[ ${LEGION_REQUIRED_RECOVERY:-} == true ]]; then
  printf 'LEGION_SELECTION_COMPLETE=%s\n' "$TESTED_SHA" >> "$GITHUB_ENV"
fi
