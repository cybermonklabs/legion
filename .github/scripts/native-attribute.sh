#!/usr/bin/env bash
# The merge bot's evidence of a failed native envoy-go leg (.github/workflows/ci-job-envoy-go.yaml's
# envoy-go legs, ci-job-envoy-go-race-docs.yaml's race-docs legs), which the leg's steps run after
# its test step failed, once the reports of its runner and Postgres are read. It always exits 0,
# so it never changes the leg's verdict: a failure here is a warning, and the bot reads a failure
# with no file as unexplained.
#
#   native-attribute.sh decide <job>
#     Appends attribute=true to $GITHUB_OUTPUT on the group route (a merge group, the train and the
#     merge bot's runs), read from $RUNNER_TEMP/ci-targets/selection.json, the run's selection
#     (the targets job records ci-route.sh's route in it), where the job's test step kept its go
#     test events under $RUNNER_TEMP/go-test-events/.
#   native-attribute.sh write <job>
#     Builds tools/bazelci/cmd/failed-targets with the leg's go and runs it over those events
#     (--go-events), which writes $RUNNER_TEMP/merge-bot/failed-targets.json: each failed package
#     and every repository file it reads, from `go list -deps -test`, as
#     packages/envoy/cievidence's FailedTargetsFile, which is never complete. It appends
#     written=true to $GITHUB_OUTPUT when the file is written, so the next step uploads it as
#     bazel-failed-<the job's check run id>. It runs no Bazel.
#
# <job> names the leg's events and the build flags of its go test:
#   envoy-go            database-skips-*.jsonl, which packages/envoy/scripts/database-skips.sh keeps
#   envoy-go-race-docs  race-memory-*.jsonl, which race_memory.py keeps; -race
#
# Usage, from the checkout's root: native-attribute.sh decide|write <job>
set -euo pipefail
trap 'exit 0' EXIT

if [ "$#" -ne 2 ] || { [ "$1" != decide ] && [ "$1" != write ]; }; then
  echo "::warning::native-attribute: usage: native-attribute.sh decide|write <job>, not '$*', so no failed-target file" >&2
  exit 0
fi
command=$1 job=$2
: "${RUNNER_TEMP:?RUNNER_TEMP must name the runner temporary directory}"
case "$job" in
  envoy-go) prefix=database-skips flags=() ;;
  envoy-go-race-docs) prefix=race-memory flags=(--go-flag=-race) ;;
  *)
    echo "::warning::native-attribute: no native leg is named '$job', so no failed-target file" >&2
    exit 0
    ;;
esac
selection=$RUNNER_TEMP/ci-targets/selection.json out=$RUNNER_TEMP/merge-bot/failed-targets.json
mapfile -t events < <(compgen -G "$RUNNER_TEMP/go-test-events/$prefix-*.jsonl" | LC_ALL=C sort)
if [ "${#events[@]}" -eq 0 ]; then
  echo "native-attribute: $job: the test step left no $prefix-*.jsonl under $RUNNER_TEMP/go-test-events, so no failed-target file"
  exit 0
fi

if [ "$command" = decide ]; then
  if ! route=$(jq -er '.route | strings' "$selection" 2> /dev/null); then
    echo "::warning::native-attribute: $job: the run's selection $selection names no route, so no failed-target file" >&2
    exit 0
  fi
  if [ "$route" != group ]; then
    echo "native-attribute: $job: the $route route, whose failures the merge bot reads no cause of, so no failed-target file"
    exit 0
  fi
  echo "attribute=true" >> "${GITHUB_OUTPUT:?native-attribute writes its output to GITHUB_OUTPUT, which is unset}"
  exit 0
fi

args=()
for file in "${events[@]}"; do
  args+=(--go-events "$file")
done
mkdir -p "$RUNNER_TEMP/merge-bot"
# go build, not go run: the envoy-go job's GOFLAGS -exec, which go build and go list ignore,
# would run the writer under the CPU record's wrapper.
writer=$RUNNER_TEMP/merge-bot/failed-targets
if go build -o "$writer" ./tools/bazelci/cmd/failed-targets &&
  "$writer" "${args[@]}" --go-module packages/envoy "${flags[@]}" --out "$out" --workspace "$PWD" && [ -f "$out" ]; then
  echo "written=true" >> "${GITHUB_OUTPUT:?native-attribute writes its output to GITHUB_OUTPUT, which is unset}"
  exit 0
fi
echo "::warning::native-attribute: $job: the failed-target writer wrote no file, so the merge bot reads this leg's failure as unexplained" >&2
