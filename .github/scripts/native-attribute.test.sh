#!/usr/bin/env bash
# Holds .github/scripts/native-attribute.sh, the merge bot's evidence of a failed native envoy-go
# leg, and the steps of .github/workflows/ci-job-envoy-go.yaml and ci-job-envoy-go-race-docs.yaml
# that run it. `decide` says attribute=true on the group route alone, where the leg kept go test
# events of its job's test step; `write` builds the writer (tools/bazelci/cmd/failed-targets) with
# go and runs it over those events and the module, under the race-docs legs' -race, and says
# written=true where the file is there; neither ever exits other than 0. A stand-in go builds a
# stand-in writer. The steps as each workflow writes them then run in a checkout after a failed
# test step of a merge group, read with the shared evaluator (workflow_expressions.py): the writer
# runs, and its upload keeps the file under the name the merge bot reads. A writer step that only
# names the command is the control.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
has() { grep -qxF -- "$2" <<<"$1" && echo true || echo false; }
count() { grep -cF -- "$2" <<<"$1" || true; }

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
root="$work/root"
mkdir -p "$root/.github/scripts" "$work/bin"
cp "$script_dir/native-attribute.sh" "$root/.github/scripts/"

# The stand-in go answers `go build -o FILE ./tools/bazelci/cmd/failed-targets` with a stand-in
# writer at FILE, and logs each command, one line of its arguments, to $STUB_LOG, as the writer
# logs its own after the word writer. The writer exits $STUB_WRITER_EXIT where set, else writes a
# failed-target file to its --out.
cat > "$work/bin/go" << 'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$STUB_LOG"
[ "$1 $2 $4" = "build -o ./tools/bazelci/cmd/failed-targets" ] || { echo "stand-in go: no answer for $*" >&2; exit 2; }
cat > "$3" << 'WRITER'
#!/usr/bin/env bash
printf 'writer %s\n' "$*" >> "$STUB_LOG"
[ -z "${STUB_WRITER_EXIT:-}" ] || exit "$STUB_WRITER_EXIT"
while [ "$#" -gt 0 ]; do
  if [ "$1" = --out ]; then
    mkdir -p "$(dirname "$2")"
    printf '{"version":1}\n' > "$2"
  fi
  shift
done
WRITER
chmod +x "$3"
SH
chmod +x "$work/bin/go"

# new_case <description> [route]: a fresh RUNNER_TEMP, $temp, holding a selection of [route]
# (group by default), two database-skips reports and one race-memory report.
new_case() {
  echo "case: $1"
  temp=$(mktemp -d "$work/temp.XXXXXX")
  mkdir -p "$temp/ci-targets" "$temp/go-test-events/cpu"
  jq -n --arg route "${2:-group}" '{route: $route, legs: {"test-arm64": {"1": {labels: ["//a:a_test"]}}}}' > "$temp/ci-targets/selection.json"
  for name in database-skips-a database-skips-b race-memory-a; do
    printf '{"Action":"fail","Package":"example.com/a"}\n' > "$temp/go-test-events/$name.jsonl"
  done
  unset STUB_WRITER_EXIT
}

# attribute <argument>...: native-attribute.sh in the checkout, with $temp as RUNNER_TEMP and
# $temp/output as GITHUB_OUTPUT; stdout in $out, stderr in $err, exit status in $status, and this
# call's own stand-in calls in $calls and outputs in $output.
attribute() {
  rm -f "$temp/output" "$temp/calls.log"
  status=0
  out=$(cd "$root" && env RUNNER_TEMP="$temp" GITHUB_OUTPUT="$temp/output" PATH="$work/bin:$PATH" STUB_LOG="$temp/calls.log" \
    bash .github/scripts/native-attribute.sh "$@" 2> "$work/err") || status=$?
  err=$(< "$work/err")
  calls=$(cat "$temp/calls.log" 2> /dev/null || true)
  output=$(cat "$temp/output" 2> /dev/null || true)
}

writer() { # writer <events file>...: the writer's arguments before its --go-module
  printf -- '--go-events %s ' "$@"
}

new_case "decide on the group route, where the leg kept its test step's events"
attribute decide envoy-go
check "exits 0" "$(is "$status" 0)"
check "tells the merge bot's steps to run" "$(is "$output" "attribute=true")"
attribute decide envoy-go-race-docs
check "the race-docs leg too" "$(is "$output" "attribute=true")"

new_case "decide on another route" pull_request
attribute decide envoy-go
check "exits 0" "$(is "$status" 0)"
check "tells the merge bot's steps nothing" "$(is "$output" "")"
check "says why" "$(contains "$out" "the pull_request route, whose failures the merge bot reads no cause of")"

new_case "decide where the leg kept no events of its test step"
rm "$temp"/go-test-events/database-skips-*.jsonl
attribute decide envoy-go
check "exits 0" "$(is "$status" 0)"
check "tells the merge bot's steps nothing, though the race-memory report is there" "$(is "$output" "")"
check "says why" "$(contains "$out" "no database-skips-\*.jsonl")"

new_case "decide with no selection, or for a job it does not know"
rm "$temp/ci-targets/selection.json"
attribute decide envoy-go
check "a missing selection exits 0" "$(is "$status" 0)"
check "  tells the merge bot's steps nothing" "$(is "$output" "")"
check "  warns" "$(contains "$err" "::warning::native-attribute: .* selection")"
new_case "  an unknown job"
attribute decide envoy-go-race
check "an unknown job exits 0" "$(is "$status" 0)"
check "  tells the merge bot's steps nothing" "$(is "$output" "")"
check "  warns, naming it" "$(contains "$err" "::warning::native-attribute: .*envoy-go-race")"

new_case "write for an envoy-go leg builds the writer with go and runs it over its database-skips reports"
attribute write envoy-go
check "exits 0" "$(is "$status" 0)"
check "builds the writer once, then runs it over the events and the module" \
  "$(is "$calls" "build -o $temp/merge-bot/failed-targets ./tools/bazelci/cmd/failed-targets
writer $(writer "$temp/go-test-events/database-skips-a.jsonl" "$temp/go-test-events/database-skips-b.jsonl")--go-module packages/envoy --out $temp/merge-bot/failed-targets.json --workspace $root")"
check "tells the upload step to keep the file" "$(is "$output" "written=true")"

new_case "write for a race-docs leg runs the writer over its race-memory report, under -race"
attribute write envoy-go-race-docs
check "exits 0" "$(is "$status" 0)"
check "runs the writer with the race build's flag" \
  "$(is "$(sed -n 's/^writer //p' <<<"$calls")" "$(writer "$temp/go-test-events/race-memory-a.jsonl")--go-module packages/envoy --go-flag=-race --out $temp/merge-bot/failed-targets.json --workspace $root")"
check "tells the upload step to keep the file" "$(is "$output" "written=true")"

new_case "a writer that fails or writes nothing leaves write at 0, with no file to keep"
export STUB_WRITER_EXIT=1
attribute write envoy-go
check "exits 0" "$(is "$status" 0)"
check "warns that the failure reads as unexplained" "$(contains "$err" "::warning::native-attribute: envoy-go: the failed-target writer wrote no file")"
check "tells the upload step nothing" "$(is "$output" "")"
unset STUB_WRITER_EXIT
rm -f "$temp"/go-test-events/database-skips-*.jsonl
attribute write envoy-go
check "write with no events exits 0" "$(is "$status" 0)"
check "  runs no writer" "$(is "$calls" "")"
check "  tells the upload step nothing" "$(is "$output" "")"

# native_step <workflow> <job> run <step id> | gate <RUNNER_TEMP>: of the job's merge-bot steps,
# with the workflow's own expressions evaluated (workflow_expressions.py): the run: of the step of
# that id, or, after a failed test step (id unit), whether the writer and the upload run, with
# each step's outputs read from <RUNNER_TEMP>/<step id>.output, the upload's artifact name as
# written (the merge bot reads bazel-failed-<check run id>) and its path.
native_step() {
  PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$@" << 'PY'
import re
import sys
from pathlib import Path

sys.path.insert(0, sys.argv[1])
import yaml  # noqa: E402
from workflow_expressions import Evaluator, interpolate, runs  # noqa: E402

workflow, job, mode = sys.argv[2], sys.argv[3], sys.argv[4]
steps = yaml.safe_load(Path(workflow).read_text())["jobs"][job]["steps"]
context = {"github": {"event_name": "merge_group"}, "inputs": {}, "matrix": {"leg": 1}}
if mode == "run":
    step = next((step for step in steps if step.get("id") == sys.argv[5]), None)
    if step is None:
        sys.exit(f"{job}: no step {sys.argv[5]}")
    print(interpolate(step["run"], Evaluator(context)))
    sys.exit(0)
temp = Path(sys.argv[5])
uploads = [step for step in steps if str(step.get("uses", "")).split("@")[0] == "actions/upload-artifact"
           and str((step.get("with") or {}).get("path", "")).endswith("/failed-targets.json")]
if len(uploads) != 1:
    sys.exit(f"{job}: {len(uploads)} uploads of failed-targets.json")
upload = uploads[0]
read = re.findall(r"steps\.([A-Za-z0-9_-]+)\.outputs\.written", str(upload.get("if", "")))
writers = [step for step in steps if read and step.get("id") == read[0]]
if len(writers) != 1:
    sys.exit(f"{job}: the upload's if: reads the written output of no step")
writer = writers[0]
outputs = {}
for step in steps:
    if step.get("id"):
        written = temp / f"{step['id']}.output"
        pairs = (line.partition("=") for line in (written.read_text().splitlines() if written.exists() else []))
        outputs[step["id"]] = {"outcome": "success", "outputs": {key: value for key, _, value in pairs}}
outputs["unit"] = {"outcome": "failure", "outputs": {}}
context.update(steps=outputs, job={}, runner={"temp": str(temp)})
evaluator = Evaluator(context, failure=True)
print(f"writer={str(runs(writer, evaluator, job + ' writer')).lower()}")
print(f"upload={str(runs(upload, evaluator, job + ' upload')).lower()}")
print(f"name={upload['with']['name']}")
print(f"path={interpolate(upload['with']['path'], evaluator)}")
PY
}

# as_workflow <workflow> <job>: a merge group's leg of <job> after its test step failed: the
# decision and the writer step's own run:, from <workflow>, in the checkout, each with
# $temp/<step id>.output as its GITHUB_OUTPUT; $gate holds what native_step says after them.
as_workflow() {
  new_case "the merge bot's steps of $2 in $(basename "$1"), as the workflow runs them"
  local id run
  for id in attribute-decide attribute; do
    run=$(native_step "$1" "$2" run "$id")
    status=0
    out=$(cd "$root" && env RUNNER_TEMP="$temp" GITHUB_OUTPUT="$temp/$id.output" PATH="$work/bin:$PATH" STUB_LOG="$temp/calls.log" \
      bash -c "$run" 2> "$work/err") || status=$?
    check "  $id exits 0" "$(is "$status" 0)"
  done
  calls=$(cat "$temp/calls.log" 2> /dev/null || true)
  gate=$(native_step "$1" "$2" gate "$temp")
}

workflows="$script_dir/../workflows"
for spec in ci-job-envoy-go.yaml:envoy-go-legs ci-job-envoy-go-race-docs.yaml:envoy-go-race-docs-leg-3 \
  ci-job-envoy-go-race-docs.yaml:envoy-go-race-docs-legs; do
  IFS=: read -r file job <<< "$spec"
  as_workflow "$workflows/$file" "$job"
  check "  the writer ran once" "$(is "$(count "$calls" "writer --go-events")" 1)"
  check "  the writer step runs after the failed test step" "$(has "$gate" "writer=true")"
  check "  the upload runs on the writer step's own output" "$(has "$gate" "upload=true")"
  check "  the upload is named as the bot reads it, bazel-failed-<check run id>" "$(has "$gate" 'name=bazel-failed-${{ job.check_run_id }}')"
  check "  the upload keeps the file the writer wrote" "$(is "$(sed -n 's/^path=//p' <<<"$gate")" "$temp/merge-bot/failed-targets.json")"
  check "  which is there" "$(is "$(test -f "$temp/merge-bot/failed-targets.json" && echo yes)" yes)"
done

broken="$work/broken.yaml"
text=$(< "$workflows/ci-job-envoy-go.yaml")
writer_line='run: bash .github/scripts/native-attribute.sh write envoy-go'
check "control: ci-job-envoy-go.yaml writes the writer's command once" "$(is "$(grep -cF -- "$writer_line" "$workflows/ci-job-envoy-go.yaml")" 1)"
printf '%s\n' "${text/"$writer_line"/run: exit 0 # bash .github/scripts/native-attribute.sh write envoy-go}" > "$broken"
as_workflow "$broken" envoy-go-legs
check "  a writer step that only names the command runs no writer" "$(is "$(count "$calls" "writer --go-events")" 0)"
check "  and its upload does not run" "$(has "$gate" "upload=false")"

summary "native-attribute.sh and the native legs' merge-bot steps"
