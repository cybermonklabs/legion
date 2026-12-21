#!/usr/bin/env bash
set -euo pipefail

tool=$1
destination=$2
case $tool in
  ci-report | spec-check | --prepare) ;;
  *) printf 'build-ci-report-tool: no CI reporting tool named %s\n' "$tool" >&2; exit 2 ;;
esac

build_tools() {
  local dir=$1
  shift
  local name label package prefix=$dir/bazel- events=$dir/build.jsonl
  # ci-executed reads the same map to include declared tool inputs in selection.
  local -A ci_bazel_tools=(
    [ci-report]=//packages/envoy/cmd/ci-report:ci-report
    [spec-check]=//packages/envoy/cmd/spec-check:spec-check
    [connections]=//packages/envoy/internal/dispatch/store/cmd/connections:connections
    [bazel-cache]=//tools/bazelci/cmd/bazel-cache:bazel-cache
    [runtime-inputs]=//tools/bazelci/cmd/runtime-inputs:runtime-inputs
    [test2json]=//bazel/go:test2json
  )
  local labels=()
  for name; do labels+=("${ci_bazel_tools[$name]}"); done
  mkdir -p "$dir"
  : > "$events"
  # A failure building one tool must not invalidate the others. Install only the
  # outputs Bazel marks successful, not any stale executable left in bazel-bin.
  bazel build --config=ci --keep_going --symlink_prefix="$prefix" \
    --build_event_json_file="$events" "${labels[@]}" || true
  for name; do
    label=${ci_bazel_tools[$name]} package=${ci_bazel_tools[$name]%:*}
    if jq -es --arg label "$label" \
      'any(.[]; .id.targetCompleted.label == $label and .completed.success == true)' "$events" >/dev/null; then
      if [ "$name" = test2json ]; then
        install -m 0755 "${prefix}bin/${package#//}/$name" "$dir/$name"
      else
        install -m 0755 "${prefix}bin/${package#//}/${name}_/$name" "$dir/$name"
      fi
    fi
  done
}

if [ "$tool" = --prepare ]; then
  tools=(connections test2json bazel-cache ci-report spec-check)
  if [ "${3:-}" = --with-runner-identity ]; then
    tools+=(runtime-inputs)
  fi
  build_tools "$destination" "${tools[@]}"
elif [ -n "${CI_LEG_TOOLS:-}" ]; then
  mkdir -p "$destination"
  install -m 0755 "$CI_LEG_TOOLS/$tool" "$destination/$tool"
else
  # The reporting action makes a fresh destination for each plan.
  if [ ! -f "$destination/tools-built" ]; then
    build_tools "$destination" ci-report spec-check
    touch "$destination/tools-built"
  fi
  if [ ! -x "$destination/$tool" ]; then
    printf 'build-ci-report-tool: Bazel did not build %s\n' "$tool" >&2
    exit 1
  fi
fi
