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
  local name label binary execution_root= events=$dir/build.jsonl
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
  # A failed target must not stop the others or let a stale executable get installed.
  bazel build --config=ci --keep_going --build_event_json_file="$events" "${labels[@]}" || true
  for name; do
    label=${ci_bazel_tools[$name]}
    if ! binary=$(jq -rs --arg label "$label" '
      def files($sets):
        $sets[.id] | .files[]?, (.fileSets[]? | files($sets));
      (map(select(.id.namedSet) | {key: .id.namedSet.id, value: .namedSetOfFiles})
       | from_entries) as $sets
      | .[]
      | select(.id.targetCompleted.label == $label and .completed.success == true)
      | [.completed.outputGroup[] | select(.name == "default") | .fileSets[] | files($sets)] as $outputs
      | if ($outputs | length) == 1 then
          $outputs[0] | [.pathPrefix[]?, .name] | join("/")
        else error("expected one default output for " + $label)
        end
    ' "$events") || [ -z "$binary" ]; then
      continue
    fi
    if [ -z "$execution_root" ]; then execution_root=$(bazel info --config=ci execution_root); fi
    if [ ! -f "$execution_root/$binary" ]; then
      printf 'build-ci-report-tool: output for %s is missing: %s\n' "$name" "$binary" >&2
      continue
    fi
    install -m 0755 "$execution_root/$binary" "$dir/$name"
  done
}

if [ "$tool" = --prepare ]; then
  tools=(connections test2json bazel-cache ci-report spec-check)
  if [ "${3:-}" = --with-runner-identity ]; then
    tools+=(runtime-inputs)
  fi
  build_tools "$destination" "${tools[@]}"
elif [ -n "${CI_LEG_TOOLS:-}" ]; then
  if [ ! -x "$CI_LEG_TOOLS/$tool" ]; then
    printf 'build-ci-report-tool: %s is missing; the setup-bazel step "Record runner and service input identities" did not build it.\n' "$tool" >&2
    exit 1
  fi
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
