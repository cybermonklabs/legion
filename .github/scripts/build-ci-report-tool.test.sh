#!/usr/bin/env bash
set -euo pipefail
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/execroot/outputs"
printf '#!/bin/sh\nprintf "spec-check fixture\\n"\n' > "$work/execroot/outputs/spec-check"
chmod +x "$work/execroot/outputs/spec-check"
cat > "$work/bin/bazel" <<'BAZEL'
#!/usr/bin/env bash
set -euo pipefail
case "$1" in
  build)
    case "$4" in
      --build_event_json_file=*) events=${4#*=} ;;
      *) exit 2 ;;
    esac
    cat > "$events" <<'BEP'
{"id":{"namedSet":{"id":"0"}},"namedSetOfFiles":{"files":[{"name":"connections","pathPrefix":["outputs"]},{"name":"another-output","pathPrefix":["outputs"]}]}}
{"id":{"targetCompleted":{"label":"//packages/envoy/internal/dispatch/store/cmd/connections:connections"}},"completed":{"success":true,"outputGroup":[{"name":"default","fileSets":[{"id":"0"}]}]}}
{"id":{"namedSet":{"id":"1"}},"namedSetOfFiles":{"files":[{"name":"ci-report","pathPrefix":["outputs"]}]}}
{"id":{"targetCompleted":{"label":"//packages/envoy/cmd/ci-report:ci-report"}},"completed":{"success":true,"outputGroup":[{"name":"default","fileSets":[{"id":"1"}]}]}}
{"id":{"namedSet":{"id":"2"}},"namedSetOfFiles":{"files":[{"name":"spec-check","pathPrefix":["outputs"]}]}}
{"id":{"targetCompleted":{"label":"//packages/envoy/cmd/spec-check:spec-check"}},"completed":{"success":true,"outputGroup":[{"name":"default","fileSets":[{"id":"2"}]}]}}
BEP
    ;;
  info)
    [[ $* == 'info --config=ci execution_root' ]]
    printf '%s\n' "$TOOL_FIXTURE_EXECROOT"
    ;;
  *) exit 2 ;;
esac
BAZEL
chmod +x "$work/bin/bazel"

status=0
PATH="$work/bin:$PATH" TOOL_FIXTURE_EXECROOT="$work/execroot" \
  bash "$script_dir/build-ci-report-tool.sh" --prepare "$work/tools" || status=$?
check 'prep succeeds when one tool has two outputs and another output is missing' "$(is "$status" 0)"
check 'neither bad tool is installed' "$([[ ! -e $work/tools/connections && ! -e $work/tools/ci-report ]] && echo true || echo false)"
check 'the later tool is installed from its reported path' "$(cmp -s "$work/execroot/outputs/spec-check" "$work/tools/spec-check" && echo true || echo false)"

status=0
message=$(CI_LEG_TOOLS="$work/tools" bash "$script_dir/build-ci-report-tool.sh" ci-report "$work/consumer" 2>&1) || status=$?
check 'consumer refuses the missing tool' "$(is "$status" 1)"
check 'consumer names the missing tool and its setup step' "$(contains "$message" 'ci-report is missing;.*Record runner and service input identities')"
summary 'reporting tool preparation'
