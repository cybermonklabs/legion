#!/usr/bin/env bash
# Tests for `check-ci-workflow-steps.sh`, which holds the steps of main-cache.yaml's two jobs equal
# to those of ci.yaml's ci job: what its two permits let through, and what they refuse. The permits
# are narrow by design — one value of one input on the setup-bazel step, and the part in the name of a
# part's artifact — so a permit widened to any value or any step fails the cases below. It also holds
# the build step to a lint of every package where the selection names the lint program, and the
# selection step to the module proxies that MODULE.bazel declares. The live pair is the other target's
# subject, //:check_ci_workflow_steps.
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

# pair <name> <ci steps> <main-cache steps> [<select steps>]: writes the pair under its own root, and
# prints it. ci also gets the selection step. select's steps are its own ones, the checkout and the
# selection step where none are given.
pair() {
  local root
  root=$(tree "$1")
  job ci 100 "$2"$'\n'"$select_step" > "$root/.github/workflows/ci.yaml"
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
# The build step lints every package, with the lines that the script looks for.
build_step=$(
  cat <<'YAML'
      - name: Build and test
        run: |
          validate=false match=0
          grep -qxE '//\.\.\.|(@@?)?//bazel/go:nogo' "$selected" || match=$?
          if [[ $match == 1 ]]; then validate=true later=; fi
          build_lints=$validate
          if grep -qxF '//...' "$selected"; then build_lints=true; fi
          phases=(test-build test build)
          if [[ $validate == false ]]; then phases+=(lint); fi
          result=0
          for phase in "${phases[@]}"; do
            status=0
            if [[ $phase == test-build ]]; then
              ci_bazel_phase=test-build bazel build "--run_validations=$validate" --build_tests_only || status=$?
            elif [[ $phase == build ]]; then
              bazel build --keep_going "--run_validations=$build_lints" || status=$?
            elif [[ $phase == lint ]]; then
              ci_lint_every_package "$result" "$build_lints" "${bazel_flags[@]}" || status=$?
            else
              bazel test "--run_validations=$validate" || status=$?
            fi
            if [[ $result == 0 ]]; then result=$status; fi
          done
          exit "$result"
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
select_steps=$(steps "$checkout_step" "$base_step" "$select_step" "$divide_step" "$keep_step")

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
check "counts the shared steps" "$(contains "$out" "job timeout (100), and its jobs hold .github/workflows/ci.yaml's 5 shared steps")"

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
run_check "$(pair no-divide "$ci_steps" "$cache_steps" "$(steps "$checkout_step" "$base_step" "$select_step" "$keep_step")")"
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
select_only='      - name: Stage the base files used by sandboxed tests
        run: echo stage'
ci_selecting=$(steps "$base_step" "$checkout_step" "$select_only" \
  "$(setup_step "$permitted_input" "$shared_input")" "$docker_step" "$build_step")
run_check "$(pair select-only "$ci_selecting" "$cache_steps" \
  "$(steps "$checkout_step" "$base_step" "$select_only" "$select_step" "$divide_step" "$keep_step")")"
check "exits 0" "$(is "$status" 0)"
run_check "$(pair select-differs "$ci_selecting" "$cache_steps" \
  "$(steps "$checkout_step" "$base_step" "${select_only/echo stage/echo all}" "$select_step" "$divide_step" "$keep_step")")"
check "fails" "$(is "$status" 1)"
check "names the job and the step" \
  "$(contains "$out" "$(differs select 'Stage the base files used by sandboxed tests')")"
check "names ci's step" "$(contains "$out" "$(absent 'Stage the base files used by sandboxed tests')")"

echo "case: an artifact named for its part passes, and any other name is refused"
upload_step='      - uses: actions/upload-artifact@0
        with:
          name: bazel-bep'
ci_uploading=$ci_steps$'\n'$upload_step
run_check "$(pair part-artifact "$ci_uploading" "$cache_steps"$'\n'"$upload_step"'-${{ matrix.part }}')"
check "exits 0" "$(is "$status" 0)"
for name in '' '-rest' '-${{ matrix.part }}-2'; do
  run_check "$(pair "artifact${name//[^a-z0-9]/}" "$ci_uploading" "$cache_steps"$'\n'"$upload_step$name")"
  check "bazel-bep$name fails" "$(is "$status" 1)"
done

lint_refusal="::error::.github/workflows/ci.yaml's step Build and test does not lint every package where the selection names"

echo "case: both files without the lint of every package are refused"
for id in other-label never-second no-phase no-pass result-dropped never-in-test-build never-in-build never-in-test; do
  case $id in
    other-label) build_edited=${build_step/"//bazel/go:nogo"/"//other:label"} ;;
    no-phase) build_edited=${build_step/"phases+=(lint)"/"true"} ;;
    result-dropped) build_edited=${build_step/'exit "$result"'/"exit 0"} ;;
    no-pass) build_edited=${build_step/ci_lint_every_package*'|| status=$?'/true} ;;
    never-second) build_edited=${build_step/"if grep -qxF '//...'"/"if grep -qF '//'"} ;;
    never-in-test-build) build_edited=${build_step/'"--run_validations=$validate" --build_tests_only'/"--build_tests_only"} ;;
    never-in-build) build_edited=${build_step/'--keep_going "--run_validations=$build_lints"'/"--keep_going --run_validations=false"} ;;
    never-in-test) build_edited=${build_step/'bazel test "--run_validations=$validate"'/"bazel test --run_validations=false"} ;;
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
  run_check "$(select_step=$select_edited pair "proxy-$id" "$ci_steps" "$cache_steps" "${select_steps/"$select_step"/"$select_edited"}")"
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
