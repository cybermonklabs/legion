#!/usr/bin/env bash
# ci_affected_targets OUT writes to OUT the targets that the change from LEGION_BASE_SHA to
# TESTED_SHA affects: Bazel-diff's affected rules, one a line, or the one line //... for every
# target.
#
# Source this file, then call the function from the tested checkout under `set -euo pipefail`, as a
# command of its own: in a condition or an && or || list, bash ignores errexit inside it. It reads
# LEGION_BASE_SHA and TESTED_SHA; GITHUB_WORKSPACE, whose .github/scripts/ci-selection-inputs.py
# runs; RUNNER_TEMP, which holds its scratch directory; BAZEL, the pinned Bazel (else the bazel on
# PATH), and the bazel-diff on PATH; and LEGION_SELECT_ALL, a reason to select every target.
#
# The caller keeps Main cache's warm comparison server ("Select affected targets with bazel-diff"
# in ci.yaml and main-cache.yaml). After it sources this file, it redefines these hooks:
#   ci_affected_targets_verify  runs before each Bazel-diff run that hashes a tree.
#   ci_affected_targets_warm    can write the base hashes with
#                               ci_affected_targets_base_hashes TREE COMMAND..., where COMMAND
#                               runs bazel-diff.
#   ci_affected_targets_cold    runs when no base hashes exist yet, before a worktree of
#                               LEGION_BASE_SHA is hashed in batch mode.

ci_affected_targets_verify() { :; }
ci_affected_targets_warm() { :; }
ci_affected_targets_cold() { :; }

# The base hashes, from TREE, in the scratch directory of the ci_affected_targets call.
ci_affected_targets_base_hashes() {
  local tree=$1
  shift
  ci_affected_targets_verify
  "$@" generate-hashes --workspacePath "$tree" --bazelPath "$bazel_bin" \
    --bazelStartupOptions=--batch --bazelStartupOptions="--output_base=$scratch/base-output" \
    "--fineGrainedHashExternalRepos=$fine_grained_repos" \
    --bazelCommandOptions=--config=ci --partialGraph "$scratch/base.json"
}

ci_affected_targets() {
  local selected=$1 scratch shared bazel_bin fine_grained_repos base_module head_module run_under runner_match
  scratch=$(mktemp -d "$RUNNER_TEMP/bazel-diff.XXXXXXXX")
  # Bazel's graph does not see these, and a change to one changes how every target builds or
  # every test runs (.github/scripts/ci-selection-inputs.py names them). A failed read fails
  # the selection rather than selecting less.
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
    ci_affected_targets_warm
    if [[ ! -s "$scratch/base.json" ]]; then
      ci_affected_targets_cold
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
        ci_affected_targets_base_hashes "$base_tree" bazel-diff
      )
    fi
    ci_affected_targets_verify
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
      if (( runner_match > 1 )); then return "$runner_match"; fi
    fi
    if [[ "$run_under" == '//...' ]]; then
      echo 'Cannot resolve the --run_under program; select all targets.'
      printf '//...\n' > "$selected"
    elif (( runner_match == 0 )); then
      printf 'The --run_under program changed (%s); select all targets.\n' "$(paste -sd ' ' <<< "$run_under")"
      printf '//...\n' > "$selected"
    fi
  fi
}
