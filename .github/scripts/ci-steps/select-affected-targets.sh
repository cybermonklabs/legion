#!/usr/bin/env bash
set -euo pipefail
if [[ -n ${LEGION_PACKAGE_TESTS:-} ]]; then
  if [[ $LEGION_PACKAGE_TESTS == required && -z ${LEGION_PACKAGE_PARTS:-} && ${LEGION_ONE_JOB:-} == true ]]; then
    # A pull request from this repository: no plan ran, and this job runs every required test.
    if [[ ${LEGION_PLAN_RESULT:-} != skipped || ${LEGION_PART_RESULT:-} != skipped ]]; then
      echo '::error::Expected one job: no package plan and no package workers.'
      exit 1
    fi
  elif [[ $LEGION_PACKAGE_TESTS == required && -z ${LEGION_PACKAGE_PARTS:-} ]]; then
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
  python3 -I "$GITHUB_WORKSPACE/.github/scripts/ci-required.py" "$LEGION_BASE_SHA" "$TESTED_SHA" "$LEGION_PACKAGE_TESTS" > "$selected"
  if [[ "$LEGION_PACKAGE_TESTS" == required ]]; then
    printf '%s\n' '//packages/envoy:edited_migrations' '//packages/envoy:squawk_migrations' >> "$selected"
    if [[ ${LEGION_BUILD_SERVICE:-} == true ]]; then
      printf '%s\n' '//docs/site:typecheck' '//docs/site:build' '//docs/site:build_keeps_no_remote_test' >> "$selected"
    fi
    LC_ALL=C sort -u -o "$selected" "$selected"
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
  base_module=$(git show "$LEGION_BASE_SHA:MODULE.bazel")
  head_module=$(git show "$TESTED_SHA:MODULE.bazel")
  if [[ "$base_module" == *'name = "legion_release_modules"'* && "$head_module" == *'name = "legion_release_modules"'* ]]; then
    fine_grained_repos+=,@legion_release_modules
  fi
  base_hashes() {
    local tree=$1
    shift
    if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then
      ci_comparison_verify_bazel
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
      base_hashes "$base_tree" bazel-diff
    )
  fi
  if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then
    ci_comparison_verify_bazel
  fi
  bazel-diff generate-hashes --workspacePath "$PWD" --bazelPath "$bazel_bin" \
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
fi
if [[ -n ${LEGION_CI_COMPARISON:-} ]]; then ci_comparison_close; fi
selected_count=$(wc -l < "$selected")
printf 'Selected %s affected target patterns.\n' "$selected_count"
# The build step requires a completed selection. Main cache comparisons mark it after release.
if [[ -z ${LEGION_CI_COMPARISON:-} || ${LEGION_MAIN_COMPARISON:-} != true ]]; then
  if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then ci_comparison_verify_bazel; fi
  printf 'LEGION_SELECTION_COMPLETE=%s\n' "$TESTED_SHA" >> "$GITHUB_ENV"
fi
