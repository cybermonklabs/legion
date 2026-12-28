#!/usr/bin/env bash
set -euo pipefail

ci_compile_only_targets() {
  local bazel=$1 selected=$2 output=$3 query=$RUNNER_TEMP/compile-only-targets.query kinds=$RUNNER_TEMP/compile-only-targets.kinds
  shift 3
  {
    printf 'let selected = set(\n' && sed '/./!d; s/.*/"&"/' "$selected" && cat <<'QUERY'
) in
let larger = attr(size, "^(medium|large|enormous)$", tests($selected)) in
let binaries = kind("^go_test(_binary)? rule$", deps($larger, 1)) in
let users = same_pkg_direct_rdeps($binaries) in
$selected intersect ($binaries + ($larger intersect $users) + kind("^(sh|service_test)_binary rule$", $users))
QUERY
  } > "$query" || return
  "$bazel" query "$@" --output=label_kind "--query_file=$query" > "$kinds" || return
  awk '
    $1 ~ /^(go_test|go_test_binary|sh_binary|sh_test|service_test|service_test_binary|timed_service_test)$/ { print $3; next }
    { printf "::error::%s is a medium or large test that holds a Go test binary, but ci-build-selection.sh does not know its rule, %s. Add the rule there if it builds nothing of its own; until then this step neither compiles nor links the test.\n", $3, $1 > "/dev/stderr"; unknown = 1 }
    END { exit unknown }
  ' "$kinds" > "$output"
}

ci_build_selection() {
  local bazel=$1 command=$2 links=${LEGION_TEST_LINKS:-} selected='' argument options=() query_options=()
  shift 2
  if [[ -z $links ]]; then
    links=all
    if [[ ${GITHUB_EVENT_NAME:-} == pull_request ]]; then links=needed; fi
  fi
  if [[ $links == all ]]; then
    "$bazel" "$command" "$@"
    return
  elif [[ $links != needed ]]; then
    printf '::error::LEGION_TEST_LINKS is %s, not all or needed.\n' "$links" >&2
    return 2
  fi
  for argument in "$@"; do
    case $argument in
      --target_pattern_file=*) selected=${argument#*=} ;;
      *) options+=("$argument") ;;
    esac
    case $argument in
      --config=ci | --repo_env=* | --repository_cache=*) query_options+=("$argument") ;;
    esac
  done
  local compiled=$RUNNER_TEMP/compile-only-targets.txt linked=$RUNNER_TEMP/linked-targets.txt
  ci_compile_only_targets "$bazel" "$selected" "$compiled" "${query_options[@]}" || return
  awk 'FNR == NR { print; next } { print "-" $0 }' "$selected" "$compiled" > "$linked" || return
  printf 'Compile %s targets of medium and large Go tests without a link; build the rest of the selection in full.\n' "$(wc -l < "$compiled")"
  if [[ -s $compiled ]]; then
    "$bazel" "$command" "${options[@]}" "--target_pattern_file=$compiled" --output_groups=compilation_outputs || return
  fi
  "$bazel" "$command" "${options[@]}" "--target_pattern_file=$linked"
}
