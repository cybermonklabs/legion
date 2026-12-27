#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/check-ci-workflow-steps.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

steps() {
  local IFS=$'\n'
  printf '%s' "$*"
}

job() {
  printf 'name: %s\njobs:\n  %s:\n    timeout-minutes: %s\n    steps:\n%s\n' "$1" "$1" "$2" "$3"
}

pair() {
  local root="$work/$1"
  mkdir -p "$root/.github/workflows"
  job ci 100 "$2" > "$root/.github/workflows/ci.yaml"
  job main-cache 100 "$3" > "$root/.github/workflows/main-cache.yaml"
  printf '%s\n' "$root"
}

run_check() {
  status=0
  out=$(bash "$script" "$1" 2>&1) || status=$?
}

setup_step() {
  printf '      - uses: ./.github/actions/setup-bazel'
  if [ "$#" -gt 0 ]; then
    printf '\n        with:'
    printf '\n          %s' "$@"
  fi
}

base_step='      - name: Find the comparison base
        run: echo base'
save_step='      - name: Save Bazel repository cache on main
        run: echo save'
checkout_step='      - name: Check out the pull request merge commit
        uses: ./.github/actions/checkout'
build_step='      - name: Build and test
        run: echo test'
docker_step='      - name: Start isolated test Docker
        run: |
          settings=$(bash bazel/tools/test-docker.sh)'
mount_block=$(
  cat <<'YAML'
          # with-tools.sh moves each requires-docker test into this cgroup to close its network,
          # and linux-sandbox mounts /sys read-only, so the test may write this one directory.
          net=$(sed -n 's/^LEGION_TEST_NET_CGROUP=//p' <<< "$settings")
          echo "build --sandbox_writable_path=/sys/fs/cgroup${net:?test-docker.sh named no LEGION_TEST_NET_CGROUP}" >> "$HOME/.bazelrc"
YAML
)
docker_step_ci="$docker_step"$'\n'"$mount_block"

permitted_input="restore-repository-cache: 'false'"
shared_input="bazel-diff: 'true'"
setup_differs='::error::shared step 2, ./.github/actions/setup-bazel, differs'
ci_steps=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step_ci" "$build_step")
cache_steps=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step" "$build_step" "$save_step")

echo "case: ci's skipped repository-cache restore and its Docker mount block pass"
run_check "$(pair permitted "$ci_steps" "$cache_steps")"
check "exits 0" "$(is "$status" 0)"

echo "case: equal repository-cache restore policies pass"
for value in default "'false'" "'true'"; do
  input=()
  [[ $value == default ]] || input+=("restore-repository-cache: $value")
  ci_equal=$(steps "$base_step" "$checkout_step" \
    "$(setup_step "$shared_input" "${input[@]}")" "$docker_step_ci" "$build_step")
  cache_equal=$(steps "$base_step" "$checkout_step" \
    "$(setup_step "$shared_input" "${input[@]}")" "$docker_step" "$build_step" "$save_step")
  run_check "$(pair "equal-${value//\'/}" "$ci_equal" "$cache_equal")"
  check "$value passes" "$(is "$status" 0)"
done

echo "case: the permitted input carrying any other value is refused"
for value in "'maybe'" "'true'" false; do
  ci_value=$(steps "$base_step" "$checkout_step" \
    "$(setup_step "restore-repository-cache: $value" "$shared_input")" "$docker_step_ci" "$build_step")
  run_check "$(pair "value-${value//\'/}" "$ci_value" "$cache_steps")"
  check "$value fails" "$(is "$status" 1)"
  check "$value names the setup-bazel step" "$(contains "$out" "$setup_differs")"
done

echo "case: the input on the main-cache side alone is refused"
ci_plain=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step_ci" "$build_step")
cache_restoring=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step" "$build_step" "$save_step")
run_check "$(pair cache-side "$ci_plain" "$cache_restoring")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: malformed setup inputs on either side are refused"
for side in ci cache; do
  ci_bad=$ci_steps
  cache_bad=$cache_steps
  if [[ $side == ci ]]; then
    ci_bad=$(steps "$base_step" "$checkout_step" \
      '      - uses: ./.github/actions/setup-bazel
        with: []' "$docker_step_ci" "$build_step")
  else
    cache_bad=$(steps "$base_step" "$checkout_step" \
      '      - uses: ./.github/actions/setup-bazel
        with: []' "$docker_step" "$build_step" "$save_step")
  fi
  run_check "$(pair "malformed-$side" "$ci_bad" "$cache_bad")"
  check "$side fails" "$(is "$status" 1)"
done

echo "case: a second input of that step differing is refused"
cache_other_input=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "bazel-diff: 'false'")" "$docker_step" "$build_step" "$save_step")
run_check "$(pair second-input "$ci_steps" "$cache_other_input")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: the permitted input on another step, beside that step's own inputs, is refused"
checkout_shared="$checkout_step"$'\n''        with:'$'\n'"          persist-credentials: 'false'"
checkout_restoring="$checkout_shared"$'\n'"          $permitted_input"
ci_other_step=$(steps "$base_step" "$checkout_restoring" \
  "$(setup_step "$shared_input")" "$docker_step_ci" "$build_step")
cache_other_step=$(steps "$base_step" "$checkout_shared" \
  "$(setup_step "$shared_input")" "$docker_step" "$build_step" "$save_step")
run_check "$(pair other-step "$ci_other_step" "$cache_other_step")"
check "fails" "$(is "$status" 1)"
check "names that step" \
  "$(contains "$out" '::error::shared step 1, Check out the pull request merge commit, differs')"

echo "case: a shared step missing from one file is refused"
cache_no_setup=$(steps "$base_step" "$checkout_step" "$docker_step" "$build_step" "$save_step")
run_check "$(pair missing-in-cache "$ci_steps" "$cache_no_setup")"
check "fails" "$(is "$status" 1)"
check "names the step each file has there" \
  "$(contains "$out" '::error::shared step 2 is ./.github/actions/setup-bazel in .github/workflows/ci.yaml and Start isolated test Docker in .github/workflows/main-cache.yaml')"
check "names the step main-cache.yaml runs out of" \
  "$(contains "$out" '::error::shared step 4 is Build and test in .github/workflows/ci.yaml and no step in .github/workflows/main-cache.yaml')"
ci_no_setup=$(steps "$base_step" "$checkout_step" "$docker_step_ci" "$build_step")
run_check "$(pair missing-in-ci "$ci_no_setup" "$cache_steps")"
check "the mirror fails" "$(is "$status" 1)"
check "the mirror names the step ci.yaml runs out of" \
  "$(contains "$out" '::error::shared step 4 is no step in .github/workflows/ci.yaml and Build and test in .github/workflows/main-cache.yaml')"

echo "case: the same steps in another order are refused"
ci_swapped=$(steps "$base_step" "$checkout_step" "$docker_step_ci" \
  "$(setup_step "$permitted_input" "$shared_input")" "$build_step")
run_check "$(pair swapped "$ci_swapped" "$cache_steps")"
check "fails" "$(is "$status" 1)"
check "names both steps" \
  "$(contains "$out" '::error::shared step 2 is Start isolated test Docker in .github/workflows/ci.yaml and ./.github/actions/setup-bazel in .github/workflows/main-cache.yaml')"

echo "case: a Docker step whose ci-only block is not that text is refused"
docker_step_edited="$docker_step"$'\n'"${mount_block/to close its network/to shut its network}"
ci_edited_mount=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step_edited" "$build_step")
run_check "$(pair edited-mount "$ci_edited_mount" "$cache_steps")"
check "fails" "$(is "$status" 1)"
check "names the Docker step" \
  "$(contains "$out" '::error::shared step 3, Start isolated test Docker, differs')"

echo "case: a second step of that Docker name refuses the mount block"
second_docker='      - name: Start isolated test Docker
        run: echo again'
ci_two_docker=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step_ci" "$second_docker" "$build_step")
cache_two_docker=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step" "$second_docker" "$build_step" "$save_step")
run_check "$(pair two-docker "$ci_two_docker" "$cache_two_docker")"
check "fails" "$(is "$status" 1)"
check "names the Docker step" \
  "$(contains "$out" '::error::shared step 3, Start isolated test Docker, differs')"

echo "case: that block at the end of another step is refused"
build_block='      - name: Build and test
        run: |
          echo test'
ci_mounted_build=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step" \
  "$build_block"$'\n'"$mount_block")
cache_plain_build=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step" "$build_block" "$save_step")
run_check "$(pair mounted-build "$ci_mounted_build" "$cache_plain_build")"
check "fails" "$(is "$status" 1)"
check "names that step" \
  "$(contains "$out" '::error::shared step 4, Build and test, differs')"

echo "case: a differing job timeout is refused"
root="$work/timeout"
mkdir -p "$root/.github/workflows"
job ci 100 "$ci_steps" > "$root/.github/workflows/ci.yaml"
job main-cache 90 "$cache_steps" > "$root/.github/workflows/main-cache.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names both timeouts" \
  "$(contains "$out" '::error::job timeout-minutes differs between .github/workflows/ci.yaml (100) and .github/workflows/main-cache.yaml (90)')"

echo "case: a job's own step listed other than once is refused"
ci_two_bases=$(steps "$base_step" "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step_ci" "$build_step")
run_check "$(pair twice-base "$ci_two_bases" "$cache_steps")"
check "a step listed twice fails" "$(is "$status" 1)"
check "counts it" \
  "$(contains "$out" "::error::.github/workflows/ci.yaml: job ci has 2 steps named 'Find the comparison base', not 1")"
cache_no_save=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step" "$build_step")
run_check "$(pair no-save "$ci_steps" "$cache_no_save")"
check "a missing cache save fails" "$(is "$status" 1)"
check "counts it" \
  "$(contains "$out" "::error::.github/workflows/main-cache.yaml: job main-cache has 0 steps named 'Save Bazel repository cache on main', not 1")"

echo "case: another setting of the setup-bazel step differing is refused"
ci_setup_if=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")"$'\n''        if: always()' \
  "$docker_step_ci" "$build_step")
run_check "$(pair setup-extra-key "$ci_setup_if" "$cache_steps")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: an input only main-cache's setup-bazel step carries is refused"
cache_extra_input=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input" "host-go: 'true'")" "$docker_step" "$build_step" "$save_step")
run_check "$(pair cache-extra-input "$ci_steps" "$cache_extra_input")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: main-cache restoring the cache beside ci's 'false' is refused"
cache_restores=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "restore-repository-cache: 'true'" "$shared_input")" \
  "$docker_step" "$build_step" "$save_step")
run_check "$(pair cache-restores "$ci_steps" "$cache_restores")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: ci's Docker run differing before that block is refused"
ci_other_docker_run=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" \
  "${docker_step/test-docker.sh/other-docker.sh}"$'\n'"$mount_block" "$build_step")
run_check "$(pair docker-prefix "$ci_other_docker_run" "$cache_steps")"
check "fails" "$(is "$status" 1)"
check "names the Docker step" \
  "$(contains "$out" '::error::shared step 3, Start isolated test Docker, differs')"

echo "case: ci's Docker run carrying that block twice is refused"
ci_block_twice=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" \
  "$docker_step_ci"$'\n'"$mount_block" "$build_step")
cache_blocked=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step_ci" "$build_step" "$save_step")
run_check "$(pair block-twice "$ci_block_twice" "$cache_blocked")"
check "fails" "$(is "$status" 1)"
check "names the Docker step" \
  "$(contains "$out" '::error::shared step 3, Start isolated test Docker, differs')"

echo "case: equal workflows need no setup action"
ci_without_setup=$(steps "$base_step" "$build_step")
cache_without_setup=$(steps "$base_step" "$build_step" "$save_step")
run_check "$(pair no-setup "$ci_without_setup" "$cache_without_setup")"
check "passes" "$(is "$status" 0)"

echo "case: a different setup action is refused"
cache_other_action=${cache_steps/.\/.github\/actions\/setup-bazel/.\/.github\/actions\/another-action}
run_check "$(pair other-action "$ci_steps" "$cache_other_action")"
check "fails" "$(is "$status" 1)"

echo "case: the Docker mount exception permits no other field difference"
ci_docker_if=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step_ci"$'\n''        if: always()' "$build_step")
run_check "$(pair docker-if "$ci_docker_if" "$cache_steps")"
check "fails" "$(is "$status" 1)"

summary "check-ci-workflow-steps.sh"
