#!/usr/bin/env bash
# Tests for `check-ci-workflow-steps.sh`, which holds main-cache.yaml's main-cache job equal to
# ci.yaml's ci job: what its two permits let through, and what they refuse. The permits are narrow
# by design — ci's writable-mount block at the end of one named Docker step, and one value of one
# input on the setup-bazel step — so a permit widened to any value, any step or any Docker run
# fails the cases below. It also holds the build step to a lint of every package where the selection
# names the lint program, and the selection step to the module proxies that MODULE.bazel declares. The
# live pair is the other target's subject, //:check_ci_workflow_steps.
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

# proxy <name>: the declaration of a module proxy.
proxy() { printf 'go_module_proxy_repository(\n    name = "%s",\n    kind = "workspace",\n)\n' "$1"; }

# tree <name>: a root of its own with the files that name the lint program and the module proxies, printed.
tree() {
  local root="$work/$1"
  mkdir -p "$root/.github/workflows" "$root/bazel/go"
  printf 'program = Label("//bazel/go:nogo")\n' > "$root/bazel/go/lint_repository.bzl"
  { proxy proxy_a; printf 'include("//bazel:more.MODULE.bazel")\n'; } > "$root/MODULE.bazel"
  proxy proxy_b > "$root/bazel/more.MODULE.bazel"
  printf '%s\n' "$root"
}

# pair <name> <ci steps> <main-cache steps>: writes the pair under its own root, and prints it.
pair() {
  local root
  root=$(tree "$1")
  job ci 100 "$2" > "$root/.github/workflows/ci.yaml"
  job main-cache 100 "$3" > "$root/.github/workflows/main-cache.yaml"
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
save_step='      - name: Save Bazel repository cache on main
        run: echo save'
checkout_step='      - name: Check out the pull request merge commit
        uses: ./.github/actions/checkout'
# The build step lints every package, with the lines that the script looks for.
build_step=$(
  cat <<'YAML'
      - name: Build and test
        run: |
          validate=false match=0
          grep -qxE '//\.\.\.|(@@?)?//bazel/go:nogo' "$selected" || match=$?
          if [[ $match == 1 ]]; then validate=true later=; fi
          status=0
          echo test || status=$?
          if [[ $validate == false ]]; then
            ci_lint_every_package "$status" "${bazel_flags[@]}" || status=$?
          fi
          exit "$status"
YAML
)
# The selection step names both module proxies in both captures.
select_step=$(
  cat <<'YAML'
      - name: Select affected targets with bazel-diff
        run: |
          proxies=--fineGrainedHashExternalRepos=@proxy_b,@proxy_a
          bazel-diff generate-hashes --workspacePath base \
            "$proxies" base.json
          bazel-diff generate-hashes "$proxies" --workspacePath head \
            head.json
YAML
)
docker_step='      - name: Start isolated test Docker
        run: |
          settings=$(bash bazel/tools/test-docker.sh)'
# The block ci alone appends to that step, as the script spells it (CI_ONLY_DOCKER_MOUNT).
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
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step_ci" "$build_step" "$select_step")
cache_steps=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step" "$build_step" "$select_step" "$save_step")

echo "case: ci's skipped repository-cache restore and its Docker mount block pass"
run_check "$(pair permitted "$ci_steps" "$cache_steps")"
check "exits 0" "$(is "$status" 0)"
check "counts the shared steps" "$(contains "$out" "job timeout (100) and its 5 shared ci steps")"

echo "case: the permitted input carrying any other value is refused"
for value in "'maybe'" "'true'" false; do
  ci_value=$(steps "$base_step" "$checkout_step" \
    "$(setup_step "restore-repository-cache: $value" "$shared_input")" "$docker_step_ci" "$build_step" "$select_step")
  run_check "$(pair "value-${value//\'/}" "$ci_value" "$cache_steps")"
  check "$value fails" "$(is "$status" 1)"
  check "$value names the setup-bazel step" "$(contains "$out" "$setup_differs")"
done

echo "case: the input on the main-cache side alone is refused"
ci_plain=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step_ci" "$build_step" "$select_step")
cache_restoring=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step" "$build_step" "$select_step" "$save_step")
run_check "$(pair cache-side "$ci_plain" "$cache_restoring")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: a second input of that step differing is refused"
cache_other_input=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "bazel-diff: 'false'")" "$docker_step" "$build_step" "$select_step" "$save_step")
run_check "$(pair second-input "$ci_steps" "$cache_other_input")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: the permitted input on another step, beside that step's own inputs, is refused"
checkout_shared="$checkout_step"$'\n''        with:'$'\n'"          persist-credentials: 'false'"
checkout_restoring="$checkout_shared"$'\n'"          $permitted_input"
ci_other_step=$(steps "$base_step" "$checkout_restoring" \
  "$(setup_step "$shared_input")" "$docker_step_ci" "$build_step" "$select_step")
cache_other_step=$(steps "$base_step" "$checkout_shared" \
  "$(setup_step "$shared_input")" "$docker_step" "$build_step" "$select_step" "$save_step")
run_check "$(pair other-step "$ci_other_step" "$cache_other_step")"
check "fails" "$(is "$status" 1)"
check "names that step" \
  "$(contains "$out" '::error::shared step 1, Check out the pull request merge commit, differs')"

echo "case: a shared step missing from one file is refused"
cache_no_setup=$(steps "$base_step" "$checkout_step" "$docker_step" "$build_step" "$select_step" "$save_step")
run_check "$(pair missing-in-cache "$ci_steps" "$cache_no_setup")"
check "fails" "$(is "$status" 1)"
check "names the step each file has there" \
  "$(contains "$out" '::error::shared step 2 is ./.github/actions/setup-bazel in .github/workflows/ci.yaml and Start isolated test Docker in .github/workflows/main-cache.yaml')"
check "names the step main-cache.yaml runs out of" \
  "$(contains "$out" '::error::shared step 5 is Select affected targets with bazel-diff in .github/workflows/ci.yaml and no step in .github/workflows/main-cache.yaml')"
ci_no_setup=$(steps "$base_step" "$checkout_step" "$docker_step_ci" "$build_step" "$select_step")
run_check "$(pair missing-in-ci "$ci_no_setup" "$cache_steps")"
check "the mirror fails" "$(is "$status" 1)"
check "the mirror names the step ci.yaml runs out of" \
  "$(contains "$out" '::error::shared step 5 is no step in .github/workflows/ci.yaml and Select affected targets with bazel-diff in .github/workflows/main-cache.yaml')"

echo "case: the same steps in another order are refused"
ci_swapped=$(steps "$base_step" "$checkout_step" "$docker_step_ci" \
  "$(setup_step "$permitted_input" "$shared_input")" "$build_step" "$select_step")
run_check "$(pair swapped "$ci_swapped" "$cache_steps")"
check "fails" "$(is "$status" 1)"
check "names both steps" \
  "$(contains "$out" '::error::shared step 2 is Start isolated test Docker in .github/workflows/ci.yaml and ./.github/actions/setup-bazel in .github/workflows/main-cache.yaml')"

echo "case: a Docker step whose ci-only block is not that text is refused"
docker_step_edited="$docker_step"$'\n'"${mount_block/to close its network/to shut its network}"
ci_edited_mount=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step_edited" "$build_step" "$select_step")
run_check "$(pair edited-mount "$ci_edited_mount" "$cache_steps")"
check "fails" "$(is "$status" 1)"
check "names the Docker step" \
  "$(contains "$out" '::error::shared step 3, Start isolated test Docker, differs')"

echo "case: a second step of that Docker name refuses the mount block"
second_docker='      - name: Start isolated test Docker
        run: echo again'
ci_two_docker=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step_ci" "$second_docker" "$build_step" "$select_step")
cache_two_docker=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step" "$second_docker" "$build_step" "$select_step" "$save_step")
run_check "$(pair two-docker "$ci_two_docker" "$cache_two_docker")"
check "fails" "$(is "$status" 1)"
check "names the Docker step" \
  "$(contains "$out" '::error::shared step 3, Start isolated test Docker, differs')"

echo "case: that block at the end of another step is refused"
ci_mounted_build=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step" \
  "$build_step"$'\n'"$mount_block" "$select_step")
cache_plain_build=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step" "$build_step" "$select_step" "$save_step")
run_check "$(pair mounted-build "$ci_mounted_build" "$cache_plain_build")"
check "fails" "$(is "$status" 1)"
check "names that step" \
  "$(contains "$out" '::error::shared step 4, Build and test, differs')"

echo "case: a differing job timeout is refused"
root=$(tree timeout)
job ci 100 "$ci_steps" > "$root/.github/workflows/ci.yaml"
job main-cache 90 "$cache_steps" > "$root/.github/workflows/main-cache.yaml"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names both timeouts" \
  "$(contains "$out" '::error::job timeout-minutes differs between .github/workflows/ci.yaml (100) and .github/workflows/main-cache.yaml (90)')"

echo "case: a job's own step listed other than once is refused"
ci_two_bases=$(steps "$base_step" "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step_ci" "$build_step" "$select_step")
run_check "$(pair twice-base "$ci_two_bases" "$cache_steps")"
check "a step listed twice fails" "$(is "$status" 1)"
check "counts it" \
  "$(contains "$out" "::error::.github/workflows/ci.yaml: job ci has 2 steps named 'Find the comparison base', not 1")"
cache_no_save=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step" "$build_step" "$select_step")
run_check "$(pair no-save "$ci_steps" "$cache_no_save")"
check "a missing cache save fails" "$(is "$status" 1)"
check "counts it" \
  "$(contains "$out" "::error::.github/workflows/main-cache.yaml: job main-cache has 0 steps named 'Save Bazel repository cache on main', not 1")"

echo "case: another setting of the setup-bazel step differing is refused"
ci_setup_if=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")"$'\n''        if: always()' \
  "$docker_step_ci" "$build_step" "$select_step")
run_check "$(pair setup-extra-key "$ci_setup_if" "$cache_steps")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: an input only main-cache's setup-bazel step carries is refused"
cache_extra_input=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input" "host-go: 'true'")" "$docker_step" "$build_step" "$select_step" "$save_step")
run_check "$(pair cache-extra-input "$ci_steps" "$cache_extra_input")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: main-cache restoring the cache beside ci's 'false' is refused"
cache_restores=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "restore-repository-cache: 'true'" "$shared_input")" \
  "$docker_step" "$build_step" "$select_step" "$save_step")
run_check "$(pair cache-restores "$ci_steps" "$cache_restores")"
check "fails" "$(is "$status" 1)"
check "names the setup-bazel step" "$(contains "$out" "$setup_differs")"

echo "case: ci's Docker run differing before that block is refused"
ci_other_docker_run=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" \
  "${docker_step/test-docker.sh/other-docker.sh}"$'\n'"$mount_block" "$build_step" "$select_step")
run_check "$(pair docker-prefix "$ci_other_docker_run" "$cache_steps")"
check "fails" "$(is "$status" 1)"
check "names the Docker step" \
  "$(contains "$out" '::error::shared step 3, Start isolated test Docker, differs')"

echo "case: ci's Docker run carrying that block twice is refused"
ci_block_twice=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$permitted_input" "$shared_input")" \
  "$docker_step_ci"$'\n'"$mount_block" "$build_step" "$select_step")
cache_blocked=$(steps "$base_step" "$checkout_step" \
  "$(setup_step "$shared_input")" "$docker_step_ci" "$build_step" "$select_step" "$save_step")
run_check "$(pair block-twice "$ci_block_twice" "$cache_blocked")"
check "fails" "$(is "$status" 1)"
check "names the Docker step" \
  "$(contains "$out" '::error::shared step 3, Start isolated test Docker, differs')"

lint_refusal="::error::.github/workflows/ci.yaml's step Build and test does not lint every package where the selection names"

echo "case: both files without the lint of every package are refused"
for id in other-label no-pass; do
  case $id in
    other-label) build_edited=${build_step/"//bazel/go:nogo"/"//other:label"} ;;
    no-pass) build_edited=${build_step/ci_lint_every_package*'|| status=$?'/true} ;;
  esac
  run_check "$(pair "$id" "${ci_steps/"$build_step"/"$build_edited"}" "${cache_steps/"$build_step"/"$build_edited"}")"
  check "$id fails" "$(is "$status" 1)"
  check "$id names the lint program" "$(contains "$out" "$lint_refusal //bazel/go:nogo")"
done

echo "case: a lint program under another name than the build step's is refused"
root=$(pair renamed "$ci_steps" "$cache_steps")
printf 'program = Label("//bazel/go:lint")\n' > "$root/bazel/go/lint_repository.bzl"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names it" "$(contains "$out" "$lint_refusal //bazel/go:lint")"

echo "case: a file that gives no one lint program is refused"
printf 'program = None\n' > "$root/bazel/go/lint_repository.bzl"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "counts the labels" "$(contains "$out" "::error::bazel/go/lint_repository.bzl gives 0 labels, not the lint program's one")"

proxy_refusal="::error::.github/workflows/ci.yaml's step Select affected targets with bazel-diff does not name exactly"

echo "case: both files without a module proxy in both captures are refused"
for id in left-out not-declared base-capture head-capture third-capture; do
  case $id in
    left-out) select_edited=${select_step/,@proxy_a/} ;;
    not-declared) select_edited=${select_step/,@proxy_a/,@proxy_a,@proxy_c} ;;
    base-capture) select_edited=${select_step/'"$proxies" base.json'/base.json} ;;
    head-capture) select_edited=${select_step/'hashes "$proxies"'/hashes} ;;
    third-capture) select_edited=$select_step$'\n''          bazel-diff generate-hashes again.json' ;;
  esac
  run_check "$(pair "proxy-$id" "${ci_steps/"$select_step"/"$select_edited"}" "${cache_steps/"$select_step"/"$select_edited"}")"
  check "$id fails" "$(is "$status" 1)"
  check "$id names the declared proxies" "$(contains "$out" "$proxy_refusal @proxy_a,@proxy_b in both captures")"
done

echo "case: a module proxy that an included file declares, and the captures do not name, is refused"
root=$(pair proxy-new "$ci_steps" "$cache_steps")
proxy proxy_c >> "$root/bazel/more.MODULE.bazel"
run_check "$root"
check "fails" "$(is "$status" 1)"
check "names it" "$(contains "$out" "$proxy_refusal @proxy_a,@proxy_b,@proxy_c in both captures")"

echo "case: declarations that the script cannot read are refused"
rm "$root/bazel/more.MODULE.bazel"
run_check "$root"
check "a missing included file fails" "$(is "$status" 1)"
check "names the file" "$(contains "$out" "$root/bazel/more.MODULE.bazel")"
: > "$root/MODULE.bazel"
run_check "$root"
check "no declaration fails" "$(is "$status" 1)"
check "counts them" "$(contains "$out" "::error::MODULE.bazel gives 0 names for 0 go_module_proxy_repository calls")"

summary "check-ci-workflow-steps.sh"
