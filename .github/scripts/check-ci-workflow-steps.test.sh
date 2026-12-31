#!/usr/bin/env bash
# Tests for `check-ci-workflow-steps.sh`, which holds the steps of main-cache.yaml's two jobs equal
# to those of ci.yaml's ci job: what its two permits let through, and what they refuse. The permits
# are narrow by design — one value of one input on the setup-bazel step, and the part in the name of a
# part's artifact — so a permit widened to any value or any step fails the cases below. The live pair
# is the other target's subject, //:check_ci_workflow_steps.
#
# Each case writes a miniature pair of workflows under a root of its own and runs the real script
# over that root.
#
# Run from anywhere: .github/scripts/check-ci-workflow-steps.test.sh
# CI runs it as the Bazel test //:check_ci_workflow_steps_test.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/check-ci-workflow-steps.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

# steps <step>...: the steps of one job, one per line.
steps() {
  local IFS=$'\n'
  printf '%s' "$*"
}

# job <name> <timeout-minutes> <steps>: a workflow whose one job, named after it, carries them.
job() {
  printf 'name: %s\njobs:\n  %s:\n    timeout-minutes: %s\n    steps:\n%s\n' "$1" "$1" "$2" "$3"
}

# pair <name> <ci steps> <main-cache steps> [<select steps>]: writes the pair under its own root, and
# prints it. select's steps are its own ones and the checkout where none are given.
pair() {
  local root="$work/$1"
  mkdir -p "$root/.github/workflows"
  job ci 100 "$2" > "$root/.github/workflows/ci.yaml"
  {
    job select 30 "${4:-$select_steps}"
    printf '\n'
    job main-cache "${cache_timeout:-100}" "$3" | sed 1,2d
  } > "$root/.github/workflows/main-cache.yaml"
  printf '%s\n' "$root"
}

# run_check <root>: `status` is the script's exit status, `out` everything it printed.
run_check() {
  status=0
  out=$(bash "$script" "$1" 2>&1) || status=$?
}

# setup_step <input>...: the setup-bazel step, with a `with:` block when it is given inputs.
setup_step() {
  printf '      - uses: ./.github/actions/setup-bazel'
  if [ "$#" -gt 0 ]; then
    printf '\n        with:'
    printf '\n          %s' "$@"
  fi
}

base_step='      - name: Find the comparison base
        run: echo base'
divide_step='      - name: Divide the selection into parts
        run: echo divide'
keep_step='      - name: Keep the selection for the parts
        run: echo keep'
fetch_step="      - name: Fetch the run's selection
        run: echo fetch"
take_step='      - name: Take this part of the selection
        run: echo take'
checkout_step='      - name: Check out the pull request merge commit
        uses: ./.github/actions/checkout'
build_step='      - name: Build and test
        run: echo test'
docker_step='      - name: Start isolated test Docker
        run: |
          settings=$(bash bazel/tools/test-docker.sh)'
select_steps=$(steps "$checkout_step" "$base_step" "$divide_step" "$keep_step")

permitted_input="restore-repository-cache: 'false'"
shared_input="bazel-diff: 'true'"
# differs <job> <step>: what the check says of a step that is not ci's.
differs() {
  printf "::error::.github/workflows/main-cache.yaml: job %s's step %s equals no step of .github/workflows/ci.yaml" "$1" "$2"
}
setup_differs=$(differs main-cache ./.github/actions/setup-bazel)
# absent <step>: what the check says of a step of ci's that no job of main-cache.yaml has.
absent() {
  printf "::error::.github/workflows/ci.yaml's step %s is in no job of .github/workflows/main-cache.yaml" "$1"
}
ci_steps=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step" "$build_step")
cache_steps=$(steps "$fetch_step" "$take_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step" "$build_step")

echo "case: ci's skipped repository-cache restore passes"
run_check "$(pair permitted "$ci_steps" "$cache_steps")"
check "exits 0" "$(is "$status" 0)"
check "counts the shared steps" "$(contains "$out" "job timeout (100), and its jobs hold .github/workflows/ci.yaml's 4 shared steps")"

echo "case: the permitted input carrying any other value is refused"
for value in "'maybe'" "'true'" false; do
  ci_value=$(steps "$base_step" "$checkout_step" \
    "$(setup_step "restore-repository-cache: $value" "$shared_input")" "$docker_step" "$build_step")
  run_check "$(pair "value-${value//\'/}" "$ci_value" "$cache_steps")"
  check "$value fails" "$(is "$status" 1)"
  check "$value names the setup-bazel step" "$(contains "$out" "$setup_differs")"
done

echo "case: the input on the main-cache side alone is refused"
ci_plain=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step" "$build_step")
cache_restoring=$(steps "$fetch_step" "$take_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step" "$build_step")
run_check "$(pair cache-side "$ci_plain" "$cache_restoring")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: a second input of that step differing is refused"
cache_other_input=$(steps "$fetch_step" "$take_step" "$checkout_step" \
  "$(setup_step "bazel-diff: 'false'")" "$docker_step" "$build_step")
run_check "$(pair second-input "$ci_steps" "$cache_other_input")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: the permitted input on another step, beside that step's own inputs, is refused"
checkout_shared="$checkout_step"$'\n''        with:'$'\n'"          persist-credentials: 'false'"
checkout_restoring="$checkout_shared"$'\n'"          $permitted_input"
ci_other_step=$(steps "$base_step" "$checkout_restoring" \
  "$(setup_step "$shared_input")" "$docker_step" "$build_step")
cache_other_step=$(steps "$fetch_step" "$take_step" "$checkout_shared" \
  "$(setup_step "$shared_input")" "$docker_step" "$build_step")
run_check "$(pair other-step "$ci_other_step" "$cache_other_step")"
check "fails" "$(is "$status" 1)"
check "names that step" \
  "$(contains "$out" "$(differs main-cache 'Check out the pull request merge commit')")"

echo "case: a shared step missing from one file is refused"
cache_no_setup=$(steps "$fetch_step" "$take_step" "$checkout_step" "$docker_step" "$build_step")
run_check "$(pair missing-in-cache "$ci_steps" "$cache_no_setup")"
check "fails" "$(is "$status" 1)"
check "names the step main-cache.yaml lacks" "$(contains "$out" "$(absent ./.github/actions/setup-bazel)")"
check "names no other step" "$(is "$(grep -c '^::error::' <<< "$out")" 1)"
ci_no_setup=$(steps "$base_step" "$checkout_step" "$docker_step" "$build_step")
run_check "$(pair missing-in-ci "$ci_no_setup" "$cache_steps")"
check "the mirror fails" "$(is "$status" 1)"
check "the mirror names the step ci.yaml lacks" "$(contains "$out" "$setup_differs")"

echo "case: the same steps in another order are refused"
ci_swapped=$(steps "$base_step" "$checkout_step" "$docker_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$build_step")
run_check "$(pair swapped "$ci_swapped" "$cache_steps")"
check "fails" "$(is "$status" 1)"
check "names both steps" \
  "$(contains "$out" '::error::.github/workflows/main-cache.yaml: job main-cache runs Start isolated test Docker after ./.github/actions/setup-bazel, and .github/workflows/ci.yaml before it')"

echo "case: a differing job timeout is refused"
run_check "$(cache_timeout=90 pair timeout "$ci_steps" "$cache_steps")"
check "fails" "$(is "$status" 1)"
check "names both timeouts" \
  "$(contains "$out" '::error::job timeout-minutes differs between .github/workflows/ci.yaml (100) and .github/workflows/main-cache.yaml (90)')"

echo "case: a job's own step listed other than once is refused"
ci_two_bases=$(steps "$base_step" "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step" "$build_step")
run_check "$(pair twice-base "$ci_two_bases" "$cache_steps")"
check "a step listed twice fails" "$(is "$status" 1)"
check "counts it" \
  "$(contains "$out" "::error::.github/workflows/ci.yaml: job ci has 2 steps named 'Find the comparison base', not 1")"
cache_no_take=$(steps "$fetch_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step" "$build_step")
run_check "$(pair no-take "$ci_steps" "$cache_no_take")"
check "a part that takes no targets fails" "$(is "$status" 1)"
check "counts it" \
  "$(contains "$out" "::error::.github/workflows/main-cache.yaml: job main-cache has 0 steps named 'Take this part of the selection', not 1")"
run_check "$(pair no-divide "$ci_steps" "$cache_steps" "$(steps "$checkout_step" "$base_step" "$keep_step")")"
check "a selection that is not divided fails" "$(is "$status" 1)"
check "counts it" \
  "$(contains "$out" "::error::.github/workflows/main-cache.yaml: job select has 0 steps named 'Divide the selection into parts', not 1")"

echo "case: another setting of the setup-bazel step differing is refused"
ci_setup_if=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")"$'\n''        if: always()' \
  "$docker_step" "$build_step")
run_check "$(pair setup-extra-key "$ci_setup_if" "$cache_steps")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: an input only main-cache's setup-bazel step carries is refused"
cache_extra_input=$(steps "$fetch_step" "$take_step" "$checkout_step" \
  "$(setup_step "$shared_input" "host-go: 'true'")" "$docker_step" "$build_step")
run_check "$(pair cache-extra-input "$ci_steps" "$cache_extra_input")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: main-cache restoring the cache beside ci's 'false' is refused"
cache_restores=$(steps "$fetch_step" "$take_step" "$checkout_step" \
  "$(setup_step "restore-repository-cache: 'true'" "$shared_input")" \
  "$docker_step" "$build_step")
run_check "$(pair cache-restores "$ci_steps" "$cache_restores")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: a step that only select holds passes, and one that differs there is refused"
select_only='      - name: Select affected targets with bazel-diff
        run: echo select'
ci_selecting=$(steps "$base_step" "$checkout_step" "$select_only" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step" "$build_step")
run_check "$(pair select-only "$ci_selecting" "$cache_steps" \
  "$(steps "$checkout_step" "$base_step" "$select_only" "$divide_step" "$keep_step")")"
check "exits 0" "$(is "$status" 0)"
run_check "$(pair select-differs "$ci_selecting" "$cache_steps" \
  "$(steps "$checkout_step" "$base_step" "${select_only/echo select/echo all}" "$divide_step" "$keep_step")")"
check "fails" "$(is "$status" 1)"
check "names the job and the step" \
  "$(contains "$out" "$(differs select 'Select affected targets with bazel-diff')")"
check "names ci's step" "$(contains "$out" "$(absent 'Select affected targets with bazel-diff')")"

echo "case: an artifact named for its part passes, and any other name is refused"
upload_step='      - uses: actions/upload-artifact@0
        with:
          name: bazel-bep'
ci_uploading=$ci_steps$'\n'$upload_step'${{ env.LEGION_REPORT_SUFFIX }}'
run_check "$(pair part-artifact "$ci_uploading" "$cache_steps"$'\n'"$upload_step"'-${{ matrix.part }}')"
check "exits 0" "$(is "$status" 0)"
for name in '' '-rest' '-${{ matrix.part }}-2'; do
  run_check "$(pair "artifact${name//[^a-z0-9]/}" "$ci_uploading" "$cache_steps"$'\n'"$upload_step$name")"
  check "bazel-bep$name fails" "$(is "$status" 1)"
done

echo "case: BUILD_SERVICE_TAILNET in the two tailnet steps passes, and anywhere else is refused"
read_step='      - name: Read the build service'"'"'s private network
        env:
          BUILD_SERVICE_TAILNET: ${{ secrets.BUILD_SERVICE_TAILNET }}
        run: '"'"'[[ -z $BUILD_SERVICE ]] || echo read'"'"
join_step='      - name: Join the build service'"'"'s private network
        uses: tailscale/github-action@0
        with:
          oauth-client-id: ${{ fromJSON(secrets.BUILD_SERVICE_TAILNET).client }}'
leaky_build_step='      - name: Build and test
        env:
          BUILD_SERVICE_TAILNET: ${{ secrets.BUILD_SERVICE_TAILNET }}
        run: echo test'
ci_joining=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step" "$read_step" "$join_step" "$build_step")
cache_joining=$(steps "$fetch_step" "$take_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step" "$read_step" "$join_step" "$build_step")
run_check "$(pair tailnet-steps "$ci_joining" "$cache_joining")"
check "the tailnet steps pass" "$(is "$status" 0)"
run_check "$(pair tailnet-build "${ci_joining/"$build_step"/"$leaky_build_step"}" \
  "${cache_joining/"$build_step"/"$leaky_build_step"}")"
check "Build and test with it fails" "$(is "$status" 1)"
check "names ci.yaml's step" "$(contains "$out" \
  "::error::.github/workflows/ci.yaml: job ci's step Build and test names BUILD_SERVICE_TAILNET, which Bazel would publish")"
check "names main-cache.yaml's step" "$(contains "$out" \
  "::error::.github/workflows/main-cache.yaml: job main-cache's step Build and test names BUILD_SERVICE_TAILNET, which Bazel would publish")"
ungated_read_step=${read_step/"[[ -z \$BUILD_SERVICE ]] || "/}
run_check "$(pair tailnet-ungated "${ci_joining/"$read_step"/"$ungated_read_step"}" \
  "${cache_joining/"$read_step"/"$ungated_read_step"}")"
check "a read step without the BUILD_SERVICE gate fails" "$(is "$status" 1)"
check "names ci.yaml's read step" "$(contains "$out" \
  "::error::.github/workflows/ci.yaml: job ci's step Read the build service's private network runs without the BUILD_SERVICE gate")"
check "names main-cache.yaml's read step" "$(contains "$out" \
  "::error::.github/workflows/main-cache.yaml: job main-cache's step Read the build service's private network runs without the BUILD_SERVICE gate")"
lower_build_step='      - name: Build and test
        env:
          NETWORK_CONFIG: ${{ secrets.build_service_tailnet }}
        run: echo test'
run_check "$(pair tailnet-lower "${ci_joining/"$build_step"/"$lower_build_step"}" \
  "${cache_joining/"$build_step"/"$lower_build_step"}")"
check "the secret in lower case fails, as GitHub reads secret names in any case" "$(is "$status" 1)"
check "names that step" "$(contains "$out" \
  "::error::.github/workflows/ci.yaml: job ci's step Build and test names BUILD_SERVICE_TAILNET, which Bazel would publish")"
root=$(pair tailnet-workflow "$ci_joining" "$cache_joining")
printf 'env:\n  BUILD_SERVICE_TAILNET: ${{ secrets.BUILD_SERVICE_TAILNET }}\n' >> "$root/.github/workflows/ci.yaml"
run_check "$root"
check "a workflow env with it fails" "$(is "$status" 1)"
check "names the workflow" "$(contains "$out" \
  "::error::.github/workflows/ci.yaml: the workflow names BUILD_SERVICE_TAILNET outside its jobs, which Bazel would publish")"

echo "case: a step that reads BUILD_SERVICE passes with the comparison base's gate, and is refused without it"
free_step="      - name: Free disk space
        env:
          LEGION_BUILD_SERVICE: \${{ secrets.BUILD_SERVICE != '' }}
        run: echo free"
gated_build_step="      - name: Build and test
        env:
          BUILD_SERVICE: \${{ env.LEGION_BASE_SIGNS_IN != 'false' && secrets.BUILD_SERVICE || '' }}
        run: echo test"
ungated_build_step="      - name: Build and test
        env:
          BUILD_SERVICE: \${{ secrets.BUILD_SERVICE }}
        run: echo test"
ci_gated=$(steps "$base_step" "$free_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step" "$read_step" "$gated_build_step")
cache_gated=$(steps "$fetch_step" "$take_step" "$free_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step" "$read_step" "$gated_build_step")
run_check "$(pair base-gated "$ci_gated" "$cache_gated")"
check "the gated step and Free disk space pass" "$(is "$status" 0)"
run_check "$(pair base-ungated "${ci_gated/"$gated_build_step"/"$ungated_build_step"}" \
  "${cache_gated/"$gated_build_step"/"$ungated_build_step"}")"
check "the step without the gate fails" "$(is "$status" 1)"
check "names ci.yaml's step" "$(contains "$out" \
  "::error::.github/workflows/ci.yaml: job ci's step Build and test reads BUILD_SERVICE without env.LEGION_BASE_SIGNS_IN != 'false'")"
check "names main-cache.yaml's step" "$(contains "$out" \
  "::error::.github/workflows/main-cache.yaml: job main-cache's step Build and test reads BUILD_SERVICE without env.LEGION_BASE_SIGNS_IN != 'false'")"
check "names no other step" "$(is "$(grep -c '^::error::' <<< "$out")" 2)"

echo "case: only the fork-exclusive steps and the host route guard may differ"
guard="        if: env.LEGION_FORK_PR != 'true'"
fork_name="Build inside the fixture sandbox"
fork_step="      - name: $fork_name
        id: fork-command
        if: env.LEGION_FORK_PR == 'true'
        run: echo sandbox"
disk_step="      - name: Free disk space
        run: echo free disk"
guarded=$(sed "/^      - /a\\$guard" <<< "$ci_steps")
for name in host-unguarded fork-unguarded changed-disk valid; do
  case "$name" in
    host-unguarded) ci_route=$(steps "${guarded/"$guard"/}" "$fork_step") ;;
    fork-unguarded) ci_route=$(steps "$guarded" "${fork_step/==/!=}") ;;
    changed-disk) ci_route=$(steps "$guarded" "$fork_step" "${disk_step/free disk/changed disk}") ;;
    valid) ci_route=$(steps "$guarded" "$fork_step" "$disk_step") ;;
  esac
  root=$(pair "$name" "$ci_route" "$(steps "$cache_steps" "$disk_step")")
  route="    env:
      LEGION_FORK_PR: \${{ github.event_name == 'pull_request' && github.event.pull_request.head.repo.full_name != github.repository }}"
  sed -i "/^    steps:$/i\\${route//$'\n'/\\n}" "$root/.github/workflows/ci.yaml"
  run_check "$root"
  case "$name" in
    host-unguarded)
      check "$name exits 1" "$(is "$status" 1)"
      check "$name identifies the step" "$(contains "$out" "Find the comparison base")"
      ;;
    fork-unguarded)
      check "$name exits 1" "$(is "$status" 1)"
      check "$name identifies the step" "$(contains "$out" "$fork_name")"
      ;;
    changed-disk)
      check "$name exits 1" "$(is "$status" 1)"
      check "$name identifies the step" "$(contains "$out" "Free disk space")"
      ;;
    valid) check "$name passes" "$(is "$status" 0)" ;;
  esac
done

summary "check-ci-workflow-steps.sh"
