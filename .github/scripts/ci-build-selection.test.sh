#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
RUNNER_TEMP=$(mktemp -d)
trap 'rm -rf "$RUNNER_TEMP"' EXIT
unset GITHUB_EVENT_NAME LEGION_TEST_LINKS

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"
# shellcheck source=.github/scripts/ci-build-selection.sh
source "$script_dir/ci-build-selection.sh"

selection="$RUNNER_TEMP/selection"
printf '//a:big\n//a:big_inner\n//a:big_run\n//a:image\n//b:script_test' > "$selection"
go_kinds='sh_test rule //a:big
go_test_binary rule //a:big_inner
sh_binary rule //a:big_run
'

stand_in() {
  local argument
  if [[ $1 == query ]]; then
    printf '%s\n' "$*" >> "$RUNNER_TEMP/queries"
    printf '%s' "$found"
    return "$query_exit"
  fi
  printf '%s\n' "$*" >> "$RUNNER_TEMP/builds"
  for argument in "$@"; do
    case $argument in
      --target_pattern_file=*) sed 's/^/  /' "${argument#*=}" >> "$RUNNER_TEMP/builds" ;;
    esac
  done
  case " $* " in
    *' --output_groups=compilation_outputs '*) return "$compile_exit" ;;
    *) return "$link_exit" ;;
  esac
}

run() {
  : > "$RUNNER_TEMP/builds"
  : > "$RUNNER_TEMP/queries"
  status=0
  out=$(ci_build_selection stand_in build --config=ci --jobs=64 --repo_env=A=b "--target_pattern_file=$selection" \
    --build_event_json_file=build.json 2>&1) || status=$?
  builds=$(<"$RUNNER_TEMP/builds")
}

full="build --config=ci --jobs=64 --repo_env=A=b --target_pattern_file=$selection --build_event_json_file=build.json
  //a:big
  //a:big_inner
  //a:big_run
  //a:image
  //b:script_test"
options='build --config=ci --jobs=64 --repo_env=A=b --build_event_json_file=build.json'
compile_only="$options --target_pattern_file=$RUNNER_TEMP/compile-only-targets.txt --output_groups=compilation_outputs
  //a:big
  //a:big_inner
  //a:big_run"
rest="$options --target_pattern_file=$RUNNER_TEMP/linked-targets.txt
  //a:big
  //a:big_inner
  //a:big_run
  //a:image
  //b:script_test
  -//a:big
  -//a:big_inner
  -//a:big_run"

found=$go_kinds query_exit=0 compile_exit=0 link_exit=0

echo "case: the merge train, which has no event name, and a push link everything"
run
check "one unchanged command without an event name" "$(is "$builds" "$full")"
check "no query" "$(is "$(<"$RUNNER_TEMP/queries")" "")"
GITHUB_EVENT_NAME=push run
check "one unchanged command for a push" "$(is "$builds" "$full")"

echo "case: a pull request compiles its larger Go tests and builds the rest in full"
GITHUB_EVENT_NAME=pull_request run
check "passes" "$(is "$status" 0)"
check "the two commands take every target between them" "$(is "$builds" "$compile_only
$rest")"
check "the query has the build's repository settings and no build option" \
  "$(is "$(<"$RUNNER_TEMP/queries")" "query --config=ci --repo_env=A=b --output=label_kind --query_file=$RUNNER_TEMP/compile-only-targets.query")"

echo "case: the switch wins over the event"
GITHUB_EVENT_NAME=pull_request LEGION_TEST_LINKS=all run
check "all links everything on a pull request" "$(is "$builds" "$full")"
LEGION_TEST_LINKS=needed run
check "needed compiles without a link elsewhere" "$(is "$builds" "$compile_only
$rest")"
LEGION_TEST_LINKS=some run
check "another value fails" "$(is "$status" 2)"
check "another value builds nothing" "$(is "$builds" "")"

echo "case: each command's failure is the step's"
compile_exit=1 GITHUB_EVENT_NAME=pull_request run
check "a compile failure fails" "$(is "$status" 1)"
check "a compile failure ends the build" "$(is "$builds" "$compile_only")"
link_exit=1 GITHUB_EVENT_NAME=pull_request run
check "a failure in the rest fails" "$(is "$status" 1)"
query_exit=7 GITHUB_EVENT_NAME=pull_request run
check "a query failure fails" "$(is "$status" 7)"
check "a query failure builds nothing" "$(is "$builds" "")"

echo "case: a larger test under a rule the script does not know"
found="${go_kinds}new_test rule //a:new
" GITHUB_EVENT_NAME=pull_request run
check "fails" "$(is "$status" 1)"
check "names the test and its rule" "$(contains "$out" '^::error:://a:new is a medium or large test .* its rule, new_test\.')"
check "builds nothing" "$(is "$builds" "")"

echo "case: a selection without a larger Go test"
found='' GITHUB_EVENT_NAME=pull_request run
check "passes" "$(is "$status" 0)"
check "one command takes the whole selection" "$(is "$builds" "$options --target_pattern_file=$RUNNER_TEMP/linked-targets.txt
  //a:big
  //a:big_inner
  //a:big_run
  //a:image
  //b:script_test")"

summary "ci-build-selection.sh"
