#!/usr/bin/env bash
# Stand-in for INFRA-7845's `.github/scripts/ci-ok-replace.sh`, its `classify` mode alone, until
# that script is on the branch: ci_router_outputs.py --classifier puts it at that path in its run
# root, and the replacement selector's harness can run it the same way.
#
#   classify <jobs file> <producer job name>
#
# answers from the map CI_REPLACEMENT_CLASSES names, one JSON object of job name to class
# (`success`, `outside` or `failure`, the classes of INFRA-7845's contract): for a name the map
# holds it writes `<name><TAB><class>` on stdout and exits 0, as the real mode does; for any other
# name it writes nothing on stdout, names the job on stderr and exits 1, as the real mode does for a
# job it cannot class. The jobs file must exist and hold one JSON array, the real mode's input;
# otherwise it exits 2, as it does for any other mode or a missing map. It makes no call.
# CI_REPLACEMENT_CLASSIFY_LOG, when set, receives one line per call, its arguments.
set -euo pipefail

if [ -n "${CI_REPLACEMENT_CLASSIFY_LOG:-}" ]; then
  printf '%s\n' "$*" >> "$CI_REPLACEMENT_CLASSIFY_LOG"
fi

if [ "$#" -ne 3 ] || [ "$1" != classify ]; then
  echo "stand-in ci-ok-replace.sh: only \`classify <jobs file> <producer job name>\` is answered, not: $*" >&2
  exit 2
fi
jobs_file=$2
name=$3
if [ -z "${CI_REPLACEMENT_CLASSES:-}" ] || [ ! -f "$CI_REPLACEMENT_CLASSES" ]; then
  echo "stand-in ci-ok-replace.sh: CI_REPLACEMENT_CLASSES names no map file" >&2
  exit 2
fi
if [ ! -f "$jobs_file" ] || ! jq -e 'type == "array"' "$jobs_file" > /dev/null 2>&1; then
  echo "stand-in ci-ok-replace.sh: $jobs_file is no jobs file (one JSON array of jobs)" >&2
  exit 2
fi
if ! class=$(jq -er --arg name "$name" 'select(has($name)) | .[$name]' "$CI_REPLACEMENT_CLASSES"); then
  echo "stand-in ci-ok-replace.sh: no class for job $name" >&2
  exit 1
fi
printf '%s\t%s\n' "$name" "$class"
