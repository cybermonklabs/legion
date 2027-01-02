#!/usr/bin/env bash
set -euo pipefail
# At the build service, Build and test gives the tested checkout's Bazel server an 8 GiB heap (ci-build-and-test.sh).
# It signs in when it has the BUILD_SERVICE secret (LEGION_TESTED_BUILD_SERVICE, the same switch) and the job may
# request an OIDC token. The selector's queries in this checkout (ci-required.py's own, or Bazel-diff's here) then give
# the same startup option, so Bazel keeps the server they start for the tests instead of restarting it.
head_startup=''
if [[ ${LEGION_TESTED_BUILD_SERVICE:-} == true && -n ${ACTIONS_ID_TOKEN_REQUEST_URL:-} &&
      -n ${ACTIONS_ID_TOKEN_REQUEST_TOKEN:-} ]]; then
  head_startup=--host_jvm_args=-Xmx8g
fi
if [[ -n ${LEGION_PACKAGE_TESTS:-} ]]; then
  if [[ $LEGION_PACKAGE_TESTS == required && -z ${LEGION_PACKAGE_PARTS:-} && ${LEGION_ONE_JOB:-} != true ]]; then
    if [[ ${LEGION_PLAN_RESULT:-} != success || ${LEGION_PART_RESULT:-} != skipped ]]; then
      echo '::error::Expected a successful plan and no package workers.'
      exit 1
    fi
    expected=$(python3 -I "$GITHUB_WORKSPACE/.github/scripts/ci-package-parts.py" plan "$LEGION_BASE_SHA" "$TESTED_SHA")
    if [[ -n $expected ]]; then
      echo "::error::The package plan lost its workers: $expected"
      exit 1
    fi
  fi
  selected="$RUNNER_TEMP/affected-targets.txt"
  recovery=$(mktemp -d "$RUNNER_TEMP/required-comparison.XXXXXXXX")/source
  LEGION_REQUIRED_RECOVERY_FILE="$recovery" \
    python3 -I "$GITHUB_WORKSPACE/.github/scripts/ci-required.py" "$LEGION_BASE_SHA" "$TESTED_SHA" "$LEGION_PACKAGE_TESTS" > "$selected"
  if [[ -f $recovery ]]; then
    [[ $(<"$recovery") == "$LEGION_BASE_SHA $TESTED_SHA" ]]
    printf '::warning::The comparison base %s has packages that do not load and that this change repairs; the selection takes their tests, all that need them, and each that holds a target of another repository, whose rules it cannot read. The check of demoted and removed tests cannot see the tests of those packages at the base, so read their test rules in this change (the selection log names the packages).\n' \
      "$LEGION_BASE_SHA"
  fi
  if [[ "$LEGION_PACKAGE_TESTS" == larger ]]; then
    python3 -I .github/scripts/ci-larger-parts.py hold "$selected" "$BEP_DIR/not-judged.txt"
  fi
  printf 'LEGION_SELECTION_COMPLETE=%s\n' "$TESTED_SHA" >> "$GITHUB_ENV"
  exit 0
fi
if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then
  source "$RUNNER_TEMP/main-comparison.sh"
  pinned_bazel=${BAZELISK_HOME:-}/downloads/sha256/${BAZELISK_VERIFY_SHA256:-}/bin/bazel
  export BAZEL=${BAZEL:-$pinned_bazel} LEGION_TARGET_BAZEL=${LEGION_TARGET_BAZEL:-$pinned_bazel}
elif [[ -n ${LEGION_CI_COMPARISON:-} ]]; then
  source "$GITHUB_WORKSPACE/.github/scripts/ci-comparison.sh"
fi
if [[ -n ${LEGION_CI_COMPARISON:-} ]]; then
  ci_comparison_traps
fi
if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then
  ci_comparison_verify_bazel
fi
scratch=$(mktemp -d "$RUNNER_TEMP/bazel-diff.XXXXXXXX")
selected="$RUNNER_TEMP/affected-targets.txt"
# Bazel's graph does not see these, and a change to one changes how every target builds or
# every test runs (.github/scripts/ci-selection-inputs.py names them). A failed read fails
# the step rather than selecting less.
shared=$(python3 "$GITHUB_WORKSPACE/.github/scripts/ci-selection-inputs.py" shared "$LEGION_BASE_SHA" "$TESTED_SHA")
if [[ -n "${LEGION_SELECT_ALL:-}" ]]; then
  printf 'No comparison base whose run passed (%s); select all targets.\n' "$LEGION_SELECT_ALL"
  printf '//...\n' > "$selected"
elif ! git cat-file -e "$LEGION_BASE_SHA:MODULE.bazel" ||
   [[ $(git show "$LEGION_BASE_SHA:.bazelversion") != "$(<.bazelversion)" ]]; then
  echo 'Bazel-diff cannot compare these workspaces with the same Bazel; select all targets.'
  printf '//...\n' > "$selected"
elif [[ "$shared" == '//...' ]]; then
  echo 'Cannot follow the shared Bazel configuration; select all targets.'
  printf '//...\n' > "$selected"
elif [[ -n "$shared" ]]; then
  printf 'A shared input of every target changed (%s); select all targets.\n' "$(paste -sd ' ' <<< "$shared")"
  printf '//...\n' > "$selected"
else
  bazel_bin=${BAZEL:-$(command -v bazel)}
  fine_grained_repos=@go_module_proxy,@go_module_proxy_served,@go_module_proxy_go_licenses,@go_module_proxy_graph
  # A comment or layout edit can change this spelling without changing the module statements.
  release_modules=$(git grep -lF 'name = "legion_release_modules"' "$LEGION_BASE_SHA" "$TESTED_SHA" -- MODULE.bazel ||
                    [[ $? == 1 ]])
  if [[ "$release_modules" == "$LEGION_BASE_SHA:MODULE.bazel"$'\n'"$TESTED_SHA:MODULE.bazel" ]]; then
    fine_grained_repos+=,@legion_release_modules
  fi
  base_hashes() {
    local tree=$1
    shift
    if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then
      ci_comparison_verify_bazel || exit $?
    fi
    "$@" generate-hashes --workspacePath "$tree" --bazelPath "$bazel_bin" \
      --bazelStartupOptions=--batch --bazelStartupOptions="--output_base=$scratch/base-output" \
      "--fineGrainedHashExternalRepos=$fine_grained_repos" \
      --bazelCommandOptions=--config=ci --partialGraph "$scratch/base.json"
  }
  if [[ -n ${LEGION_CI_COMPARISON:-} ]] && ci_comparison_matches &&
     ci_comparison_paths && ci_comparison_clean && [[ -s "$LEGION_CI_COMPARISON/rules" ]]; then
    base_hashes "$comparison_tree" ci_comparison_hash
  fi
  if [[ ! -s "$scratch/base.json" ]]; then
    if [[ -n ${LEGION_CI_COMPARISON:-} ]]; then ci_comparison_close; fi
    (
      base_tree=$scratch/base
      remove_base_tree() {
        local status=$? cleanup=0
        git worktree remove --force "$base_tree" || cleanup=$?
        exit "$(( status != 0 ? status : cleanup ))"
      }
      git worktree add --quiet --detach "$base_tree" "$LEGION_BASE_SHA"
      trap remove_base_tree EXIT
      trap 'exit 130' INT
      trap 'exit 143' TERM
      if ! base_hashes "$base_tree" bazel-diff; then
        rm -f -- "$scratch/base.json"
        tested_tree=$PWD
        unloaded=$(cd "$base_tree" && BAZEL="$bazel_bin" python3 -I "$GITHUB_WORKSPACE/bazel/bazel_patterns.py" \
          empty-unloaded "$tested_tree" --batch --output_base="$scratch/base-output")
        [[ -n $unloaded ]]
        base_hashes "$base_tree" bazel-diff
        printf '::warning::The comparison base %s does not load %s; select every target there and all that need them.\n' \
          "$LEGION_BASE_SHA" "$(paste -sd ' ' <<< "$unloaded")"
      fi
    )
  fi
  if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then
    ci_comparison_verify_bazel
  fi
  bazel-diff generate-hashes --workspacePath "$PWD" --bazelPath "$bazel_bin" ${head_startup:+"--bazelStartupOptions=$head_startup"} \
    "--fineGrainedHashExternalRepos=$fine_grained_repos" \
    --bazelCommandOptions=--config=ci --partialGraph --baseHashes "$scratch/base.json" \
    --partialGraphRebuildPattern go.mod,go.sum,go.work.sum "$scratch/head.json"
  bazel-diff get-impacted-targets --startingHashes "$scratch/base.json" \
    --finalHashes "$scratch/head.json" --targetType Rule --output "$selected"
  # Every test runs under .bazelrc's --run_under program, and no test's graph edge reaches
  # it: when the selection holds that program's rule, every test is affected.
  run_under=$(python3 "$GITHUB_WORKSPACE/.github/scripts/ci-selection-inputs.py" run-under "$TESTED_SHA")
  runner_match=1
  if [[ -n "$run_under" && "$run_under" != '//...' ]]; then
    sed -E 's/^@@?//' "$selected" > "$scratch/normalized-targets.txt"
    runner_match=0
    grep -qxF -f /dev/stdin "$scratch/normalized-targets.txt" <<< "$run_under" || runner_match=$?
    if (( runner_match > 1 )); then exit "$runner_match"; fi
  fi
  if [[ "$run_under" == '//...' ]]; then
    echo 'Cannot resolve the --run_under program; select all targets.'
    printf '//...\n' > "$selected"
  elif (( runner_match == 0 )); then
    printf 'The --run_under program changed (%s); select all targets.\n' "$(paste -sd ' ' <<< "$run_under")"
    printf '//...\n' > "$selected"
  fi
  # A Go test with shards is the suite <test> beside <test>_shard_1. Each test in the suite affects it, and
  # Bazel would expand it into all of them. The affected ones have lines of their own.
  python3 -I - "$scratch/head.json" "$selected" <<'PY'
import json
import sys
from pathlib import Path

labels, selected = json.loads(Path(sys.argv[1]).read_text())["hashes"], Path(sys.argv[2])
selected.write_text("".join(f"{label}\n" for label in selected.read_text().split() if f"{label}_shard_1" not in labels))
PY
fi
if [[ -n ${LEGION_CI_COMPARISON:-} ]]; then ci_comparison_close; fi
selected_count=$(wc -l < "$selected")
printf 'Selected %s affected target patterns.\n' "$selected_count"
# The build step requires a completed selection. Main cache comparisons mark it after release.
if [[ -z ${LEGION_CI_COMPARISON:-} || ${LEGION_MAIN_COMPARISON:-} != true ]]; then
  if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then ci_comparison_verify_bazel; fi
  printf 'LEGION_SELECTION_COMPLETE=%s\n' "$TESTED_SHA" >> "$GITHUB_ENV"
fi
