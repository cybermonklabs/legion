#!/usr/bin/env bash
# Tests for .github/actions/go-test-events-check, its Bazel-evidence branch
# (.github/scripts/go-test-events-check.sh), and the parts of .github/actions/bazel-test that write
# what that branch reads: the invocation's identity line, the reading of each result's duration and
# the refusal of an events file another result already wrote.
#
# Each row of ROWS below is one case: a function row_<id> that runs the real step bodies of the
# two actions, read from their action.yml with python3's yaml, as the runner runs a composite bash
# step (bash --noprofile --norc -eo pipefail), over a copy of a capture under
# testdata/go-test-events-check/ or over a labelled derivative of one that the row writes.
# testdata/go-test-events-check/MANIFEST.md names the run, job, artifact and member each capture
# was copied from, and each derivative D<n> the rows write: its base file, that file's SHA-256, each
# field it changes and the value. A capture is kept as the artifact zip GitHub served, or as the
# member files copied from one; the recorded conversion under test2json/ is kept gzipped. Before
# any row the harness holds every kept file to its SHA-256 in SHA256SUMS, extracts the zips and the
# recording into its scratch directory, and holds each extracted file to its SHA-256 in
# MEMBERS.sha256, so a derivative's base is the file the manifest names.
#
# The check's step runs with GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT unset, unless a row sets them,
# since the captures are of other runs. The bazel-test steps run with three stand-ins, written
# below and put first on PATH or under a stand-in action directory:
#   bazel                  writes a captured BEP file as the invocation's --build_event_json_file,
#                          with the events that describe an invocation (its command, its explicit
#                          startup and command options, and the client environment's
#                          GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT and LEGION_TEST_RUNTIME_ID) written
#                          from its own invocation, as Bazel writes them, and each test.log URI
#                          pointed at the capture's log; with no BEP to write it writes nothing;
#   go                     answers `go tool test2json -t -p <package>` with the conversion of the
#                          log on its stdin recorded under testdata/go-test-events-check/test2json/
#                          (named by the log's SHA-256), with the package it was given;
#   bazel/bazel-select.sh  answers `leg` with the labels of the reached file it is given.
#
# P12 reads dispatch-browser.yaml's shard-step conditions. The shared expression reader evaluates
# them with Actions precedence over every string-equality class of lane and ci-ok-changes: each
# compared literal and one other value. Only comparisons of those inputs with string literals,
# joined by &&, || and parentheses, are in scope. Each real lane's selected step then runs alone
# with the same stand-ins in a fresh job directory; P7 keeps the second-step refusal case.
#
#   .github/scripts/go-test-events-check.test.sh [row ...]
# runs every row, or the named ones, and prints each row's tally, then the total.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

ROWS=(
  "P1 a complete executed Go result, its unique events mapping and package pass: accepted, with the result's BEP duration"
  "P2 the same result with its events file removed or cut before the package terminal: refused, never read as not run"
  "P3 a result reused locally or remotely, with no fresh events: accepted as provenance, with no time"
  "P4 a complete invocation that selected only vet and other non-Go targets: accepted, with no Go execution"
  "P5 a selected Go target with no result, or a BEP cut short or missing, the identity line kept: refused, naming the invocation"
  "P6 a complete failed result and a failed BEP: accepted as failed evidence, with the result's BEP duration"
  "P7 two configurations, two attempts, two packages whose file names meet, a second step of one leg: unique mappings, collisions refused"
  "P8 each shape of a result's duration: the proto3 zero and a zero millis kept, every other shape refused naming the result"
  "P9 a native go test caller: the existing *.jsonl test unchanged"
  "P10 events with the converter's clock, its Time stamps, or another result's duration or file: refused"
  "P12 dispatch-browser's shard steps: no lane selects both, and each lane's selected step succeeds alone"
)

fixtures="$script_dir/testdata/go-test-events-check"
data="$work/captures"
log="$data/bazel-bep-dispatch-memory-cistore-1/testlogs/packages/envoy/internal/cistore/cistore_test/test.log"
cistore=dispatch-memory-cistore-1
cistore_label=//packages/envoy/internal/cistore:cistore_test
cistore_config=5ffd4e273755c0693361fef71828299b1b288dd9d9713632947d0bde65e88370
cistore_events=bazel-cistore-1-packages-envoy-internal-cistore-cistore_test-1-1-1.jsonl
infra=envoy-infra-go-envoy-infra-go-1
infra_prefix=bazel-envoy-infra-go-1-packages-envoy-infra
cistore_flags='--config=memory --test_filter=^(TestTheCIStoreHeapServer|TestTheListenersCIStoreKeepsItsMemoryAsTheBucketDoubles)$ --test_timeout=2400'
identity_keys='["command","flags","job","leg","legs","name","run_attempt","run_id","runtime_id","startup_flags","unit","workflow"]'

echo "case: every capture is the byte copy MANIFEST.md names"
# sha256sum -c reads only the names a list holds, so each check also holds those names to the files
# there are: a kept file or a member no list names would otherwise pass unread.
kept_names=$(cd "$fixtures" && find -L . -type f ! -path ./MANIFEST.md ! -path ./SHA256SUMS -printf '%P\n' | LC_ALL=C sort)
check "SHA256SUMS holds every kept file" \
  "$( (cd "$fixtures" && sha256sum --quiet -c SHA256SUMS) > /dev/null 2>&1 &&
    [ "$(cut -c67- "$fixtures/SHA256SUMS" | LC_ALL=C sort)" = "$kept_names" ] && echo true || echo false)"
extracted_names=$(python3 - "$fixtures" "$data" << 'PY' | LC_ALL=C sort
import gzip
import shutil
import sys
import zipfile
from pathlib import Path

kept, captures = Path(sys.argv[1]), Path(sys.argv[2])
for path in sorted(kept.rglob("*")):
    if path.is_dir() or path.name in ("SHA256SUMS", "MEMBERS.sha256", "MANIFEST.md"):
        continue
    relative = path.relative_to(kept)
    if path.suffix == ".zip":
        with zipfile.ZipFile(path) as archive:
            archive.extractall(captures / relative.with_suffix(""))
            for member in archive.infolist():
                if not member.is_dir():
                    print(relative.with_suffix("") / member.filename)
        continue
    target = captures / (relative.with_suffix("") if path.suffix == ".gz" else relative)
    target.parent.mkdir(parents=True, exist_ok=True)
    with (gzip.open(path) if path.suffix == ".gz" else path.open("rb")) as source, target.open("wb") as copy:
        shutil.copyfileobj(source, copy)
    if path.suffix == ".gz":
        print(relative.with_suffix(""))
PY
)
check "MEMBERS.sha256 holds every extracted member" \
  "$( (cd "$data" && sha256sum --quiet -c "$fixtures/MEMBERS.sha256") > /dev/null 2>&1 &&
    [ "$(cut -c67- "$fixtures/MEMBERS.sha256" | LC_ALL=C sort)" = "$extracted_names" ] && echo true || echo false)"

# The step bodies the rows run, read from the action files.
bodies="$work/bodies"
mkdir -p "$bodies"
python3 - "$repo/.github/actions/go-test-events-check/action.yml" "$repo/.github/actions/bazel-test/action.yml" "$bodies" << 'PY'
import sys
from pathlib import Path

import yaml

check, producer, out = sys.argv[1], sys.argv[2], Path(sys.argv[3])


def body(path, name):
    for step in yaml.safe_load(Path(path).read_text())["runs"]["steps"]:
        if name in (step.get("name"), step.get("id")):
            return step["run"]
    sys.exit(f"{path} has no step {name}")


(out / "check.sh").write_text(body(check, "Check the job kept go test events"))
(out / "run.sh").write_text(body(producer, "run"))
(out / "keep.sh").write_text(body(producer, "Keep each target's test.xml, test.log and outputs beside the BEP file"))
(out / "events.sh").write_text(body(producer, "Keep each Go test target's test2json events"))
PY

# The stand-ins.
stand="$work/stand-in"
mkdir -p "$stand/bin" "$stand/action/.github/actions/bazel-test" "$stand/action/bazel"
cat > "$stand/bin/bazel" << 'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$STANDIN_CALLS"
startup=()
while [ "$#" -gt 0 ] && [[ $1 == --* ]]; do
  startup+=("$1")
  shift
done
command=$1
shift
bep=
for word in "$@"; do
  case $word in --build_event_json_file=*) bep=${word#*=} ;; esac
done
if [ -n "${STANDIN_BEP:-}" ]; then
  jq -rR --arg command "$command" --arg log "file://$STANDIN_LOG" \
    --argjson startup "$(jq -nc '$ARGS.positional' --args -- "${startup[@]}")" \
    --argjson explicit "$(jq -nc '$ARGS.positional' --args -- "$@")" '
    def client($k; $v): if startswith("--client_env=\($k)=") then "--client_env=\($k)=\($v)" else . end;
    fromjson as $e
    | if $e.id.started then $e | .started.command = $command | tojson
      elif $e.id.unstructuredCommandLine then $e
        | .unstructuredCommandLine.args |= map(client("GITHUB_RUN_ID"; $ENV.GITHUB_RUN_ID)
            | client("GITHUB_RUN_ATTEMPT"; $ENV.GITHUB_RUN_ATTEMPT)
            | client("LEGION_TEST_RUNTIME_ID"; $ENV.LEGION_TEST_RUNTIME_ID))
        | tojson
      elif $e.id.optionsParsed then $e
        | .optionsParsed.explicitCmdLine = $explicit
        | if $startup == [] then del(.optionsParsed.explicitStartupOptions)
          else .optionsParsed.explicitStartupOptions = $startup end
        | tojson
      elif $e.id.testResult then $e
        | .testResult.testActionOutput |= map(if .name == "test.log" then .uri = $log else . end)
        | tojson
      else . end' "$STANDIN_BEP" > "$bep"
fi
exit "${STANDIN_EXIT:-0}"
SH
cat > "$stand/bin/go" << 'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "$#" -ne 5 ] || [ "$1 $2 $3 $4" != "tool test2json -t -p" ]; then
  echo "stand-in go: called as go $*" >&2
  exit 2
fi
sum=$(sha256sum | cut -c1-64)
recording="$STANDIN_RECORDINGS/$sum.jsonl"
if [ ! -f "$recording" ]; then
  echo "stand-in go: no recorded conversion of a log with SHA-256 $sum" >&2
  exit 1
fi
jq -c --arg package "$5" '.Package = $package' "$recording"
SH
cat > "$stand/action/bazel/bazel-select.sh" << 'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "$1" != leg ]; then
  echo "stand-in bazel-select.sh: called as $*" >&2
  exit 2
fi
grep -v '^whole$' "$2"
SH
chmod +x "$stand/bin/bazel" "$stand/bin/go" "$stand/action/bazel/bazel-select.sh"

# The workspace the bazel-test steps run in: the files its run step hashes into the runtime
# identity, and the go.mod files its events step finds a package's module by.
ws="$work/ws"
mkdir -p "$ws/.github/workflows" "$ws/packages/envoy" "$ws/packages/envoy-internal"
printf 'name: stand-in caller of bazel-test\n' > "$ws/.github/workflows/ci-job-dispatch-memory.yaml"
printf 'images: []\n' > "$ws/.github/ci-images.yaml"
printf 'tools: []\n' > "$ws/.github/ci-tools.yaml"
printf 'module github.com/sjawhar/envoy\n' > "$ws/packages/envoy/go.mod"
printf 'module example.test/envoy-internal\n' > "$ws/packages/envoy-internal/go.mod"

tsv() {
  local IFS=$'\t'
  echo "$*"
}

# capture <case> <capture directory under testdata>: a fresh copy of the capture as the case's
# $RUNNER_TEMP/go-test-events; prints the case's runner temp.
capture() {
  local temp="$work/$1"
  rm -rf "$temp"
  mkdir -p "$temp"
  cp -R "$data/$2" "$temp/go-test-events"
  chmod -R u+w "$temp"
  echo "$temp"
}

# edit_lines <file> <selector> <edit>: rewrites each JSON line of the file the jq selector holds
# for with the jq edit (no line where the edit gives none), and keeps every other line byte for
# byte.
edit_lines() {
  local tmp
  tmp=$(mktemp "$work/edit.XXXXXX")
  jq -rR "fromjson as \$e | if (\$e | $2) then (\$e | $3 | tojson) else . end" "$1" > "$tmp"
  mv "$tmp" "$1"
}

# identify <temp> <name> <job> <unit> <leg> <legs> <workflow>: derivative D1, the ledger line of
# <name> replaced with the identity line bazel-test writes before Bazel starts, its values read
# from the invocation's own BEP: the command, the explicit startup options, the unit's flags
# (the explicit command options between --config=ci and the action's own
# --nozip_undeclared_test_outputs) and the client environment's run, attempt and runtime identity.
identify() {
  local events="$1/go-test-events" line
  line=$(jq -R 'fromjson? // empty' "$events/bazel/$2/bep.json" | jq -sc \
    --arg name "$2" --arg job "$3" --arg unit "$4" --arg leg "$5" --arg legs "$6" --arg workflow "$7" '
    def client($k): first(.[] | select(.id.unstructuredCommandLine) | .unstructuredCommandLine.args[]
      | select(startswith("--client_env=\($k)=")) | ltrimstr("--client_env=\($k)="));
    first(.[] | select(.id.optionsParsed) | .optionsParsed) as $options
    | {name: $name, job: $job, unit: $unit, leg: $leg, legs: $legs,
       command: first(.[] | select(.id.started) | .started.command), workflow: $workflow,
       runtime_id: client("LEGION_TEST_RUNTIME_ID"),
       flags: ($options.explicitCmdLine | .[1:index("--nozip_undeclared_test_outputs")]),
       startup_flags: ($options.explicitStartupOptions // []),
       run_id: client("GITHUB_RUN_ID"), run_attempt: client("GITHUB_RUN_ATTEMPT")}')
  edit_lines "$events/bazel/invocations.jsonl" ".name == \"$2\"" "$line"
}

# The real cistore capture with D1, and the real envoy-infra-go capture with D1.
cistore_case() {
  local temp
  temp=$(capture "$1" go-test-events-149205900553)
  identify "$temp" "$cistore" dispatch-memory cistore 1 1 .github/workflows/ci-job-dispatch-memory.yaml
  echo "$temp"
}
infra_case() {
  local temp
  temp=$(capture "$1" go-test-events-149205900728)
  identify "$temp" "$infra" envoy-infra-go envoy-infra-go 1 1 .github/workflows/ci-job-envoy-infra-go.yaml
  echo "$temp"
}

# check_dir <temp> [NAME=value ...]: the check action's step over <temp>/go-test-events; its
# stdout and stderr in out, its exit status in status.
check_dir() {
  local temp=$1
  shift
  set +e
  out=$(env -u GITHUB_RUN_ID -u GITHUB_RUN_ATTEMPT "$@" RUNNER_TEMP="$temp" \
    GITHUB_ACTION_PATH="$repo/.github/actions/go-test-events-check" \
    bash --noprofile --norc -eo pipefail "$bodies/check.sh" 2>&1)
  status=$?
  set -e
}

# result_of <invocation> <label> [attempt] [configuration prefix]: the check's result line(s) of
# that result; invocation_of <name>: its invocation line; refused <invocation> <code>: whether the
# check refused the invocation with that code.
result_of() {
  awk -F'\t' -v inv="$1" -v label="$2" -v attempt="${3:-}" -v config="${4:-}" \
    '$1 == "result" && $2 == inv && $3 == label && (attempt == "" || $6 == attempt) && (config == "" || $7 == config)' <<< "$out"
}
invocation_of() {
  awk -F'\t' -v inv="$1" '$1 == "invocation" && $2 == inv' <<< "$out"
}
refused() {
  grep -qF -- "::error::go-test-events-check: $1: $2: " <<< "$out" && echo true || echo false
}

# leg_steps <temp> <job> <unit> <leg> <flags> <startup flags> <BEP or empty> <bazel's exit>
# [workflow] [changes]: the reached file of the leg naming the cistore target, then bazel-test's
# three steps for one test leg, each run whatever the one before it did, as their `if: always()`
# runs them, with the stand-in bazel writing the BEP as its own (D22); the run step's output in
# out and its status in status, the others' in keep_status and events_status.
leg_steps() {
  local temp=$1 job=$2 unit=$3 leg=$4 common
  mkdir -p "$temp/bazel-reached/$job"
  printf '%s\n' "$cistore_label" > "$temp/bazel-reached/$job/$unit.$leg.txt"
  : > "$temp/github-output"
  common=(RUNNER_TEMP="$temp" GITHUB_WORKSPACE="$ws" PATH="$stand/bin:$PATH"
    STANDIN_CALLS="$temp/bazel-calls" STANDIN_BEP="$7" STANDIN_EXIT="$8" STANDIN_LOG="$log"
    STANDIN_RECORDINGS="$data/test2json" GITHUB_RUN_ID=777 GITHUB_RUN_ATTEMPT=2)
  set +e
  out=$(cd "$ws" && env "${common[@]}" JOB="$job" WORKFLOW_FILE="${9:-.github/workflows/ci-job-dispatch-memory.yaml}" \
    CHANGES="${10:-}" UNIT="$unit" LEG="$leg" FLAGS="$5" STARTUP_FLAGS="$6" COMMAND=test GO_CPU_EXEC= LIST_ONLY=false \
    DOWNLOAD=success GITHUB_ACTION_PATH="$stand/action/.github/actions/bazel-test" GITHUB_OUTPUT="$temp/github-output" \
    bash --noprofile --norc -eo pipefail "$bodies/run.sh" 2>&1)
  status=$?
  (cd "$ws" && env "${common[@]}" OUT="$temp/bazel-test/$job-$unit-$leg" COMMAND=test \
    bash --noprofile --norc -eo pipefail "$bodies/keep.sh") > "$temp/keep.out" 2>&1
  keep_status=$?
  (cd "$ws" && env "${common[@]}" OUT="$temp/bazel-test/$job-$unit-$leg" UNIT="$unit" LEG="$leg" \
    bash --noprofile --norc -eo pipefail "$bodies/events.sh") > "$temp/events.out" 2>&1
  events_status=$?
  set -e
}

# events_step <temp> <BEP>: bazel-test's step "Keep each Go test target's test2json events" alone
# over the BEP as the cistore leg's, with each test.log URI pointed at the capture's log (D23),
# after a run step that left the leg's ledger directory and its empty executed.jsonl; its output in
# out and its status in status.
events_step() {
  local temp=$1 out_dir="$1/bazel-test/$cistore"
  mkdir -p "$out_dir" "$temp/go-test-events/bazel/$cistore"
  : > "$temp/go-test-events/bazel/$cistore/executed.jsonl"
  jq -rR --arg log "file://$log" 'fromjson as $e | if $e.id.testResult then $e
    | .testResult.testActionOutput |= map(if .name == "test.log" then .uri = $log else . end) | tojson
    else . end' "$2" > "$out_dir/bep.json"
  set +e
  out=$(cd "$ws" && env RUNNER_TEMP="$temp" GITHUB_WORKSPACE="$ws" PATH="$stand/bin:$PATH" \
    STANDIN_RECORDINGS="$data/test2json" OUT="$out_dir" UNIT=cistore LEG=1 \
    bash --noprofile --norc -eo pipefail "$bodies/events.sh" 2>&1)
  status=$?
  set -e
}

# The result line of the cistore capture's one result, with <status>, <terminal>, <seconds>,
# <events> and <verdict>.
cistore_result() {
  tsv result "$cistore" "$cistore_label" 1 1 1 "${cistore_config:0:12}" "$1" "$2" "$3" "$4" "$5" "$6"
}

row_P1() {
  local temp line runtime
  echo "case: the real cistore capture"
  temp=$(cistore_case p1-cistore)
  check_dir "$temp"
  check "the check accepts it" "$(is "$status" 0)"
  check "its result is complete, bound to its BEP duration of 94.383 s" \
    "$(is "$(result_of "$cistore" "$cistore_label")" "$(cistore_result executed PASSED pass 94.383 "$cistore_events" complete)")"
  check "its invocation is complete: one Go result executed, none reused, no other result, exit 0" \
    "$(is "$(invocation_of "$cistore")" "$(tsv invocation "$cistore" complete 1 0 0 0)")"

  echo "case: the real envoy-infra-go capture, its gcp_test among three Go results and a step test"
  temp=$(infra_case p1-infra)
  check_dir "$temp"
  check "the check accepts it" "$(is "$status" 0)"
  check "gcp_test is complete with its BEP duration of 188.011 s" \
    "$(is "$(result_of "$infra" //packages/envoy/infra/gcp:gcp_test | cut -f10-13)" "$(tsv pass 188.011 "$infra_prefix-gcp-gcp_test-1-1-1.jsonl" complete)")"
  check "core_test is complete with 167.408 s" \
    "$(is "$(result_of "$infra" //packages/envoy/infra/core:core_test | cut -f11,13)" "$(tsv 167.408 complete)")"
  check "seed_test is complete with 3.316 s" \
    "$(is "$(result_of "$infra" //packages/envoy/infra/seed:seed_test | cut -f11,13)" "$(tsv 3.316 complete)")"
  check "the invocation counts three executed Go results and one other result" \
    "$(is "$(invocation_of "$infra")" "$(tsv invocation "$infra" complete 3 0 1 0)")"

  echo "case: bazel-test's steps replayed over the cistore capture's BEP and log"
  temp="$work/p1-replay"
  mkdir -p "$temp"
  leg_steps "$temp" dispatch-memory cistore 1 "$cistore_flags" --host_jvm_args=-Xmx1g \
    "$data/go-test-events-149205900553/bazel/$cistore/bep.json" 0
  check "the three steps succeed" "$(is "$status $keep_status $events_status" "0 0 0")"
  line=$(cat "$temp/go-test-events/bazel/invocations.jsonl" 2> /dev/null || true)
  check "the ledger holds one line, written before Bazel started, with every field of the identity" \
    "$(is "$(jq -sc 'if length == 1 then .[0] | keys else "lines: \(length)" end' <<< "$line" 2> /dev/null)" "$identity_keys")"
  runtime=$(cd "$ws" && sha256sum -- .github/workflows/ci-job-dispatch-memory.yaml .github/ci-images.yaml .github/ci-tools.yaml | sha256sum | cut -c1-64)
  check "the line holds the invocation's name, job, unit, leg, legs, command, workflow, run and attempt" \
    "$(is "$(jq -c '[.name, .job, .unit, .leg, .legs, .command, .workflow, .run_id, .run_attempt]' <<< "$line" 2> /dev/null)" \
      '["dispatch-memory-cistore-1","dispatch-memory","cistore","1","1","test",".github/workflows/ci-job-dispatch-memory.yaml","777","2"]')"
  check "the line holds the runtime identity the action computed and passed to Bazel" \
    "$(is "$(jq -r .runtime_id <<< "$line" 2> /dev/null)" "$runtime")"
  check "the line holds the unit's flags and startup flags, word by word as Bazel got them" \
    "$(is "$(jq -c '[.flags, .startup_flags]' <<< "$line" 2> /dev/null)" \
      '[["--config=memory","--test_filter=^(TestTheCIStoreHeapServer|TestTheListenersCIStoreKeepsItsMemoryAsTheBucketDoubles)$","--test_timeout=2400"],["--host_jvm_args=-Xmx1g"]]')"
  check "the events file is byte for byte the one the real run published" \
    "$(cmp -s "$temp/go-test-events/$cistore_events" "$data/go-test-events-149205900553/$cistore_events" && echo true || echo false)"
  check "executed.jsonl is byte for byte the real run's" \
    "$(cmp -s "$temp/go-test-events/bazel/$cistore/executed.jsonl" "$data/go-test-events-149205900553/bazel/$cistore/executed.jsonl" && echo true || echo false)"
  check_dir "$temp"
  check "the check accepts the replayed directory" "$(is "$status" 0)"
  check "with the same complete result and BEP duration" \
    "$(is "$(result_of "$cistore" "$cistore_label")" "$(cistore_result executed PASSED pass 94.383 "$cistore_events" complete)")"
}

row_P2() {
  local temp
  echo "case: the cistore capture with its events file removed (D2)"
  temp=$(cistore_case p2-removed)
  rm "$temp/go-test-events/$cistore_events"
  check_dir "$temp"
  check "the check refuses it" "$(is "$status" 1)"
  check "the refusal names the invocation and the missing events" "$(refused "$cistore" events-missing)"
  check "the result is executed and refused, with no time: unknown, not a result that did not run" \
    "$(is "$(result_of "$cistore" "$cistore_label")" "$(cistore_result executed PASSED - - "$cistore_events" refused)")"
  check "the invocation is refused" "$(is "$(invocation_of "$cistore" | cut -f3)" refused)"

  echo "case: the cistore capture with its events file cut before the package terminal (D3)"
  temp=$(cistore_case p2-cut)
  head -n -2 "$data/go-test-events-149205900553/$cistore_events" > "$temp/go-test-events/$cistore_events"
  check_dir "$temp"
  check "the check refuses it" "$(is "$status" 1)"
  check "the refusal names the invocation and the absent package terminal" "$(refused "$cistore" events-no-terminal)"
  check "the result is executed and refused, with no terminal and no time" \
    "$(is "$(result_of "$cistore" "$cistore_label")" "$(cistore_result executed PASSED - - "$cistore_events" refused)")"
}

row_P3() {
  local temp kind edit
  for kind in local remote; do
    if [ "$kind" = local ]; then edit='.testResult.cachedLocally = true'; else edit='.testResult.executionInfo.cachedRemotely = true'; fi
    echo "case: the cistore capture's result reused $kind, its events and mapping gone (D4-$kind)"
    temp=$(cistore_case "p3-$kind")
    edit_lines "$temp/go-test-events/bazel/$cistore/bep.json" .id.testResult "$edit"
    : > "$temp/go-test-events/bazel/$cistore/executed.jsonl"
    rm "$temp/go-test-events/$cistore_events"
    check_dir "$temp"
    check "the check accepts it" "$(is "$status" 0)"
    check "the result reads as reused-$kind, with no events and no time" \
      "$(is "$(result_of "$cistore" "$cistore_label")" "$(cistore_result "reused-$kind" PASSED - - - reused)")"
    check "the invocation claims no executed result" "$(is "$(invocation_of "$cistore")" "$(tsv invocation "$cistore" complete 0 1 0 0)")"
    check "the directory the upload publishes still holds the ledger, the selection and the BEP" \
      "$(cd "$temp/go-test-events" && test -s bazel/invocations.jsonl && test -s "bazel/$cistore/targets.txt" && test -s "bazel/$cistore/bep.json" && echo true || echo false)"
  done

  echo "case: a reused result that still has an events mapping and file (D5)"
  temp=$(cistore_case p3-stale)
  edit_lines "$temp/go-test-events/bazel/$cistore/bep.json" .id.testResult '.testResult.cachedLocally = true'
  check_dir "$temp"
  check "the check refuses it" "$(is "$status" 1)"
  check "the refusal names the invocation and the mapping of a reused result" "$(refused "$cistore" mapping-reused)"
  check "the result gets no time" "$(is "$(result_of "$cistore" "$cistore_label" | cut -f11,13)" "$(tsv - refused)")"
}

row_P4() {
  local temp name=envoy-go-skips-1
  echo "case: the real skip counter capture that selected only vet and script targets"
  temp=$(capture p4-vet go-test-events-148984174311)
  identify "$temp" "$name" envoy-go skips 1 1 .github/workflows/ci-job-envoy-go.yaml
  check_dir "$temp"
  check "the check accepts it with no events file" "$(is "$status" 0)"
  check "the invocation claims no Go result, and counts its six other results" \
    "$(is "$(invocation_of "$name")" "$(tsv invocation "$name" complete 0 0 6 0)")"
  check "no result line claims a Go execution" "$(is "$(grep -c "^result" <<< "$out" || true)" 0)"

  echo "case: the same capture with a selected label the BEP never configured (D6)"
  temp=$(capture p4-unconfigured go-test-events-148984174311)
  identify "$temp" "$name" envoy-go skips 1 1 .github/workflows/ci-job-envoy-go.yaml
  printf '%s\n' "$cistore_label" >> "$temp/go-test-events/bazel/$name/targets.txt"
  check_dir "$temp"
  check "the check refuses it: an unconfigured selection proves no absence of Go" "$(is "$status" 1)"
  check "the refusal names the invocation and the unconfigured target" "$(refused "$name" target-unconfigured)"
}

row_P5() {
  local temp name=envoy-go-alone-1 line
  echo "case: the real alone capture, cancelled with its BEP cut after 13 events"
  temp=$(capture p5-cancelled go-test-events-149000013199)
  identify "$temp" "$name" envoy-go alone 1 1 .github/workflows/ci-job-envoy-go.yaml
  check_dir "$temp"
  check "the check refuses it" "$(is "$status" 1)"
  check "the refusal names the invocation and the incomplete BEP" "$(refused "$name" bep-incomplete)"
  check "the invocation is refused" "$(is "$(invocation_of "$name" | cut -f3)" refused)"

  echo "case: the cistore capture with its BEP removed, its identity line kept (D7)"
  temp=$(cistore_case p5-no-bep)
  rm "$temp/go-test-events/bazel/$cistore/bep.json"
  check_dir "$temp"
  check "the check refuses it, the events file beside it notwithstanding" "$(is "$status" 1)"
  check "the refusal names the invocation and the missing BEP" "$(refused "$cistore" bep-missing)"

  echo "case: the envoy-infra-go capture with gcp_test's result removed from the BEP (D8)"
  temp=$(infra_case p5-no-result)
  edit_lines "$temp/go-test-events/bazel/$infra/bep.json" '.id.testResult.label == "//packages/envoy/infra/gcp:gcp_test"' empty
  check_dir "$temp"
  check "the check refuses it" "$(is "$status" 1)"
  check "the refusal names the invocation and the missing result" "$(refused "$infra" result-missing)"
  check "and names gcp_test" "$(has "$out" "//packages/envoy/infra/gcp:gcp_test")"
  check "core_test and seed_test stay complete beside it: one valid target hides no missing one" \
    "$(is "$(result_of "$infra" //packages/envoy/infra/core:core_test | cut -f13) $(result_of "$infra" //packages/envoy/infra/seed:seed_test | cut -f13)" "complete complete")"
  check "the invocation is refused" "$(is "$(invocation_of "$infra" | cut -f3)" refused)"

  echo "case: bazel-test's steps when Bazel writes no BEP"
  temp="$work/p5-no-bazel"
  mkdir -p "$temp"
  leg_steps "$temp" dispatch-memory cistore 1 "$cistore_flags" "" "" 1
  check "the run step fails as Bazel failed" "$(is "$status" 1)"
  line=$(cat "$temp/go-test-events/bazel/invocations.jsonl" 2> /dev/null || true)
  check "the identity line Bazel never reached is kept, with every field" \
    "$(is "$(jq -sc 'if length == 1 then .[0] | keys else "lines: \(length)" end' <<< "$line" 2> /dev/null)" "$identity_keys")"
  check "the selection is kept beside it" \
    "$(is "$(cat "$temp/go-test-events/bazel/$cistore/targets.txt" 2> /dev/null)" "$cistore_label")"
  check_dir "$temp"
  check "the check refuses the directory" "$(is "$status" 1)"
  check "the refusal names the invocation and the missing BEP" "$(refused "$cistore" bep-missing)"
}

row_P6() {
  local temp
  echo "case: the cistore capture as a complete failed result and a failed BEP (D9)"
  temp=$(cistore_case p6-failed)
  edit_lines "$temp/go-test-events/bazel/$cistore/bep.json" .id.testResult '.testResult.status = "FAILED"'
  edit_lines "$temp/go-test-events/bazel/$cistore/bep.json" .id.testSummary \
    '.testSummary.overallStatus = "FAILED" | .testSummary.failed = .testSummary.passed | del(.testSummary.passed)'
  edit_lines "$temp/go-test-events/bazel/$cistore/bep.json" .id.buildFinished \
    'del(.finished.overallSuccess) | .finished.exitCode = {name: "TESTS_FAILED", code: 3}'
  edit_lines "$temp/go-test-events/$cistore_events" \
    '(.Test == null and (.Action == "pass" or .Output == "PASS\n")) or (.Test == "TestTheListenersCIStoreKeepsItsMemoryAsTheBucketDoubles" and .Action == "pass")' \
    'if .Action == "pass" then .Action = "fail" else .Output = "FAIL\n" end'
  check_dir "$temp"
  check "the check accepts it: a failed complete result is evidence" "$(is "$status" 0)"
  check "the result is complete and failed, with its BEP duration of 94.383 s" \
    "$(is "$(result_of "$cistore" "$cistore_label")" "$(cistore_result executed FAILED fail 94.383 "$cistore_events" complete)")"
  check "the invocation is complete, with the BEP's exit code 3" \
    "$(is "$(invocation_of "$cistore")" "$(tsv invocation "$cistore" complete 1 0 0 3)")"
}

# The cistore BEP with a second result of the cistore target in another configuration, and its
# test summary (D10).
second_configuration() {
  local bep=$1 other=c0ffee0000000000000000000000000000000000000000000000000000000002
  jq -c --arg other "$other" 'select(.id.testResult or .id.testSummary)
    | (.id[] | .configuration.id) = $other' "$bep" > "$work/second.jsonl"
  cat "$work/second.jsonl" >> "$bep"
}

# The cistore capture with a second Go target, //packages/envoy-internal/cistore:cistore_test,
# selected, configured, with a result and a test summary, whose events file name meets the cistore
# target's (D12).
second_package() {
  local events="$1/go-test-events" other=//packages/envoy-internal/cistore:cistore_test
  printf '%s\n' "$other" >> "$events/bazel/$cistore/targets.txt"
  edit_lines "$events/bazel/$cistore/bep.json" .id.started \
    "(.children[] | select(.pattern) | .pattern.pattern) += [\"$other\"]"
  edit_lines "$events/bazel/$cistore/bep.json" .id.pattern ".id.pattern.pattern += [\"$other\"]"
  jq -c --arg other "$other" 'select(.id.targetConfigured or .id.testResult or .id.testSummary)
    | (.id[] | .label) = $other | del(.children)' "$events/bazel/$cistore/bep.json" > "$work/package.jsonl"
  cat "$work/package.jsonl" >> "$events/bazel/$cistore/bep.json"
}

row_P7() {
  local temp temp2 mapping first bep
  echo "case: two configurations of the cistore target, both mapped to one events file (D10, D11)"
  temp=$(cistore_case p7-configurations)
  second_configuration "$temp/go-test-events/bazel/$cistore/bep.json"
  mapping=$(cat "$temp/go-test-events/bazel/$cistore/executed.jsonl")
  jq -c '.id.configuration.id = "c0ffee0000000000000000000000000000000000000000000000000000000002"' <<< "$mapping" \
    >> "$temp/go-test-events/bazel/$cistore/executed.jsonl"
  check_dir "$temp"
  check "the check refuses it" "$(is "$status" 1)"
  check "the refusal names the invocation and the collision" "$(refused "$cistore" mapping-collision)"
  check "and names both configurations" "$(is "$(has "$out" "${cistore_config:0:12}") $(has "$out" c0ffee000000)" "true true")"

  echo "case: two attempts of the cistore target, a failed one and a passed retry, each with its own file (D13)"
  temp=$(cistore_case p7-attempts)
  bep="$temp/go-test-events/bazel/$cistore/bep.json"
  jq -c 'select(.id.testResult) | .id.testResult.attempt = 2
    | .testResult.testAttemptDurationMillis = "93001" | .testResult.testAttemptDuration = "93.001s"' "$bep" > "$work/retry.jsonl"
  edit_lines "$bep" .id.testResult '.testResult.status = "FAILED"'
  edit_lines "$bep" .id.testSummary '.testSummary.overallStatus = "FLAKY" | .testSummary.totalRunCount = 2 | .testSummary.attemptCount = 2'
  cat "$work/retry.jsonl" >> "$bep"
  first="$temp/go-test-events/$cistore_events"
  jq -c 'if .Test == null and .Action == "pass" then .Elapsed = 93.001 else . end' "$first" \
    > "$temp/go-test-events/${cistore_events%-1.jsonl}-2.jsonl"
  edit_lines "$first" '.Test == null and .Action == "pass"' '.Action = "fail"'
  jq -c '.id.attempt = 2 | .events |= sub("-1[.]jsonl$"; "-2.jsonl")' "$temp/go-test-events/bazel/$cistore/executed.jsonl" \
    > "$work/mapping.jsonl"
  cat "$work/mapping.jsonl" >> "$temp/go-test-events/bazel/$cistore/executed.jsonl"
  check_dir "$temp"
  check "the check accepts both attempts" "$(is "$status" 0)"
  check "attempt 1 is retained as a complete failure of 94.383 s" \
    "$(is "$(result_of "$cistore" "$cistore_label" 1 | cut -f9-11,13)" "$(tsv FAILED fail 94.383 complete)")"
  check "attempt 2 is retained as a complete pass of 93.001 s" \
    "$(is "$(result_of "$cistore" "$cistore_label" 2 | cut -f9-11,13)" "$(tsv PASSED pass 93.001 complete)")"
  check "the invocation counts both executed attempts" "$(is "$(invocation_of "$cistore" | cut -f3,4)" "$(tsv complete 2)")"

  echo "case: two packages whose file names meet, both mapped to one events file (D12)"
  temp=$(cistore_case p7-packages)
  second_package "$temp"
  jq -c '.id.label = "//packages/envoy-internal/cistore:cistore_test"' "$temp/go-test-events/bazel/$cistore/executed.jsonl" \
    > "$work/mapping.jsonl"
  cat "$work/mapping.jsonl" >> "$temp/go-test-events/bazel/$cistore/executed.jsonl"
  check_dir "$temp"
  check "the check refuses it" "$(is "$status" 1)"
  check "the refusal names the invocation and the collision" "$(refused "$cistore" mapping-collision)"
  check "and names both targets" "$(is "$(has "$out" "$cistore_label") $(has "$out" //packages/envoy-internal/cistore:cistore_test)" "true true")"

  echo "case: a second step of the same unit and leg listed in the ledger (D14)"
  temp=$(cistore_case p7-second-step)
  head -n 1 "$temp/go-test-events/bazel/invocations.jsonl" > "$work/line.jsonl"
  cat "$work/line.jsonl" >> "$temp/go-test-events/bazel/invocations.jsonl"
  check_dir "$temp"
  check "the check refuses it" "$(is "$status" 1)"
  check "the refusal names the invocation listed twice" "$(refused "$cistore" invocation-duplicate)"

  echo "case: bazel-test's events step over two configurations of the cistore target (D10)"
  temp="$work/p7-producer-configurations"
  mkdir -p "$temp"
  cp "$data/go-test-events-149205900553/bazel/$cistore/bep.json" "$work/two-configurations.json"
  second_configuration "$work/two-configurations.json"
  events_step "$temp" "$work/two-configurations.json"
  check "the step fails" "$(is "$status" 1)"
  check "and names both result ids, by their configurations" \
    "$(is "$(has "$out" "$cistore_config") $(has "$out" c0ffee0000000000000000000000000000000000000000000000000000000002)" "true true")"
  check "the first result's events file is kept, byte for byte the real one" \
    "$(cmp -s "$temp/go-test-events/$cistore_events" "$data/go-test-events-149205900553/$cistore_events" && echo true || echo false)"
  check "executed.jsonl maps the first result alone" \
    "$(cmp -s "$temp/go-test-events/bazel/$cistore/executed.jsonl" "$data/go-test-events-149205900553/bazel/$cistore/executed.jsonl" && echo true || echo false)"

  echo "case: bazel-test's events step over two packages whose file names meet (D12)"
  temp=$(cistore_case p7-producer-packages-source)
  second_package "$temp"
  temp2="$work/p7-producer-packages"
  mkdir -p "$temp2"
  events_step "$temp2" "$temp/go-test-events/bazel/$cistore/bep.json"
  check "the step fails" "$(is "$status" 1)"
  check "and names both result ids, by their labels" \
    "$(is "$(has "$out" "\"$cistore_label\"") $(has "$out" '"//packages/envoy-internal/cistore:cistore_test"')" "true true")"
  check "the first result's events file is kept, byte for byte the real one" \
    "$(cmp -s "$temp2/go-test-events/$cistore_events" "$data/go-test-events-149205900553/$cistore_events" && echo true || echo false)"
  check "executed.jsonl maps the first result alone" \
    "$(is "$(jq -sc 'map(.id.label)' "$temp2/go-test-events/bazel/$cistore/executed.jsonl")" "[\"$cistore_label\"]")"

  echo "case: a second bazel-test step of the same job, unit and leg"
  temp="$work/p7-producer-second-step"
  mkdir -p "$temp"
  bep="$data/go-test-events-149205900553/bazel/$cistore/bep.json"
  leg_steps "$temp" dispatch-memory cistore 1 "$cistore_flags" "" "$bep" 0
  cp -R "$temp/go-test-events" "$work/after-first"
  leg_steps "$temp" dispatch-memory cistore 1 "$cistore_flags" "" "$bep" 0
  check "the second run step fails" "$(is "$status" 1)"
  check "and names the invocation whose evidence it would write over" "$(has "$out" "$cistore")"
  check "Bazel ran once, for the first step alone" "$(is "$(wc -l < "$temp/bazel-calls")" 1)"
  check "every file of the first step's evidence is kept as it was" \
    "$(diff -r "$work/after-first" "$temp/go-test-events" > /dev/null && echo true || echo false)"
  check "the later steps of the second invocation, which run anyway, succeed and write nothing" \
    "$(is "$keep_status $events_status" "0 0")"
}

# One row of the duration table: <name>~<jq edit of the result event>~<seconds, or refused>.
DURATIONS=(
  "proto3-zero~del(.testResult.testAttemptDurationMillis) | .testResult.testAttemptDuration = \"0s\"~0"
  "zero-millis~.testResult.testAttemptDurationMillis = \"0\"~0"
  "duration-alone~del(.testResult.testAttemptDurationMillis)~94.383"
  "no-duration~del(.testResult.testAttemptDurationMillis, .testResult.testAttemptDuration)~refused"
  "millis-negative~.testResult.testAttemptDurationMillis = \"-5\"~refused"
  "millis-negative-number~.testResult.testAttemptDurationMillis = -5~refused"
  "millis-fraction~.testResult.testAttemptDurationMillis = \"12.5\"~refused"
  "millis-fraction-number~.testResult.testAttemptDurationMillis = 12.5~refused"
  "millis-infinity~.testResult.testAttemptDurationMillis = \"infinity\"~refused"
  "millis-exponent~.testResult.testAttemptDurationMillis = \"1e1000\"~refused"
  "millis-nan~.testResult.testAttemptDurationMillis = \"nan\"~refused"
  "millis-past-int64~.testResult.testAttemptDurationMillis = \"99999999999999999999\"~refused"
  "millis-past-duration-range~.testResult.testAttemptDurationMillis = \"315576000000001\"~refused"
  "millis-empty~.testResult.testAttemptDurationMillis = \"\"~refused"
  "millis-word~.testResult.testAttemptDurationMillis = \"abc\"~refused"
  "millis-boolean~.testResult.testAttemptDurationMillis = true~refused"
  "duration-negative~del(.testResult.testAttemptDurationMillis) | .testResult.testAttemptDuration = \"-1s\"~refused"
  "duration-no-unit~del(.testResult.testAttemptDurationMillis) | .testResult.testAttemptDuration = \"1.5\"~refused"
  "duration-exponent~del(.testResult.testAttemptDurationMillis) | .testResult.testAttemptDuration = \"1e3s\"~refused"
  "duration-ten-digits~del(.testResult.testAttemptDurationMillis) | .testResult.testAttemptDuration = \"1.0000000001s\"~refused"
  "duration-past-range~del(.testResult.testAttemptDurationMillis) | .testResult.testAttemptDuration = \"315576000001s\"~refused"
  "duration-number~del(.testResult.testAttemptDurationMillis) | .testResult.testAttemptDuration = 1.5~refused"
)

row_P8() {
  local entry name edit want temp bep elapsed terminal
  for entry in "${DURATIONS[@]}"; do
    IFS='~' read -r name edit want <<< "$entry"
    echo "case: duration $name (D15-$name)"
    bep="$work/duration-$name.json"
    cp "$data/go-test-events-149205900553/bazel/$cistore/bep.json" "$bep"
    edit_lines "$bep" .id.testResult "$edit"
    temp="$work/p8-producer-$name"
    rm -rf "$temp"
    mkdir -p "$temp"
    events_step "$temp" "$bep"
    if [ "$want" = refused ]; then
      check "bazel-test's events step fails" "$(is "$status" 1)"
      check "naming the result by label, run, shard and attempt" "$(has "$out" "$cistore_label run 1 shard 1 attempt 1")"
      check "and writes no events file and no mapping" \
        "$(is "$(find "$temp/go-test-events" -maxdepth 1 -name '*.jsonl' | wc -l) $(wc -c < "$temp/go-test-events/bazel/$cistore/executed.jsonl")" "0 0")"
      elapsed=0
    else
      terminal=$(jq -c 'select(.Test == null and .Action == "pass") | .Elapsed' "$temp/go-test-events/$cistore_events" 2> /dev/null || true)
      check "bazel-test's events step succeeds" "$(is "$status" 0)"
      check "its package terminal holds $want s" "$(is "$terminal" "$want")"
      elapsed=$want
    fi
    # The check reads the same BEP beside the real events file, whose package terminal holds the
    # kept value, or 0 where the duration is refused, so a reading that fell back to 0 would pass.
    temp=$(cistore_case "p8-check-$name")
    cp "$bep" "$temp/go-test-events/bazel/$cistore/bep.json"
    edit_lines "$temp/go-test-events/$cistore_events" '.Test == null and .Action == "pass"' ".Elapsed = $elapsed"
    check_dir "$temp"
    if [ "$want" = refused ]; then
      check "the check refuses it" "$(is "$status" 1)"
      check "the refusal names the invocation and the invalid duration" "$(refused "$cistore" duration-invalid)"
      check "and the result by label, run, shard and attempt" "$(has "$out" "$cistore_label run 1 shard 1 attempt 1")"
      check "the result gets no time" "$(is "$(result_of "$cistore" "$cistore_label" | cut -f11,13)" "$(tsv - refused)")"
    else
      check "the check accepts it" "$(is "$status" 0)"
      check "the result is complete with $want s" "$(is "$(result_of "$cistore" "$cistore_label" | cut -f11,13)" "$(tsv "$want" complete)")"
    fi
  done
}

row_P9() {
  local temp="$work/p9"
  echo "case: a native caller's directory with one real go test -json events file"
  mkdir -p "$temp/native/go-test-events"
  cp "$data/go-test-events-149205900951/quoted-path-control/samples/space-head.jsonl" "$temp/native/go-test-events/space-head.jsonl"
  check_dir "$temp/native"
  check "the check accepts it" "$(is "$status" 0)"
  check "and reads it as the native branch does, with no Bazel invocation" "$(is "$(grep -c '^invocation' <<< "$out" || true)" 0)"

  echo "case: a native caller's empty directory"
  mkdir -p "$temp/empty/go-test-events"
  check_dir "$temp/empty"
  check "the check refuses it" "$(is "$status" 1)"

  echo "case: a native caller's directory holding only the CPU record's runner file"
  mkdir -p "$temp/cpu/go-test-events/cpu/runner"
  printf 'stand-in\n' > "$temp/cpu/go-test-events/cpu/runner/stat-end.txt"
  check_dir "$temp/cpu"
  check "the check refuses it" "$(is "$status" 1)"

  echo "case: a directory with Bazel events files and no ledger"
  mkdir -p "$temp/no-ledger/go-test-events"
  cp "$data/go-test-events-149205900553/$cistore_events" "$temp/no-ledger/go-test-events/"
  check_dir "$temp/no-ledger"
  check "the native branch reads it and accepts its *.jsonl" "$(is "$status" 0)"
}

row_P10() {
  local temp
  echo "case: the package terminal holds the converter's own clock, 0.001 s (D16)"
  temp=$(cistore_case p10-converter-clock)
  edit_lines "$temp/go-test-events/$cistore_events" '.Test == null and .Action == "pass"' '.Elapsed = 0.001'
  check_dir "$temp"
  check "the check refuses it" "$(is "$status" 1)"
  check "the refusal names the invocation and the Elapsed that is not the BEP duration" "$(refused "$cistore" events-elapsed)"
  check "the result gets no time" "$(is "$(result_of "$cistore" "$cistore_label" | cut -f11,13)" "$(tsv - refused)")"

  echo "case: the converter's events with their Time stamps kept, the BEP duration bound (D17)"
  temp=$(cistore_case p10-time)
  jq -c 'if .Test == null and .Action == "pass" then .Elapsed = 94.383 else . end' \
    "$data/test2json/$(sha256sum < "$log" | cut -c1-64).jsonl" > "$temp/go-test-events/$cistore_events"
  check_dir "$temp"
  check "the check refuses it" "$(is "$status" 1)"
  check "the refusal names the invocation and the conversion-time stamps" "$(refused "$cistore" events-timed)"

  echo "case: the package terminal borrows the 93.062 s of the same target's result in run 48513455183 (D18)"
  temp=$(cistore_case p10-borrowed-duration)
  edit_lines "$temp/go-test-events/$cistore_events" '.Test == null and .Action == "pass"' '.Elapsed = 93.062'
  check_dir "$temp"
  check "the check refuses it" "$(is "$status" 1)"
  check "the refusal names the invocation and the Elapsed that is not this BEP's duration" "$(refused "$cistore" events-elapsed)"

  echo "case: core_test and seed_test each mapped to the other's events file (D19)"
  temp=$(infra_case p10-swapped)
  edit_lines "$temp/go-test-events/bazel/$infra/executed.jsonl" '.events | test("core_test|seed_test")' \
    '.events |= if test("core_test") then sub("core-core_test"; "seed-seed_test") else sub("seed-seed_test"; "core-core_test") end'
  check_dir "$temp"
  check "the check refuses it" "$(is "$status" 1)"
  check "the refusal names the invocation and a mapping to another result's file" "$(refused "$infra" mapping-name)"
  check "both results get no time, and gcp_test stays complete" \
    "$(is "$(result_of "$infra" //packages/envoy/infra/core:core_test | cut -f13) $(result_of "$infra" //packages/envoy/infra/seed:seed_test | cut -f13) $(result_of "$infra" //packages/envoy/infra/gcp:gcp_test | cut -f13)" "refused refused complete")"

  echo "case: a failed BEP result whose events say pass (D20)"
  temp=$(cistore_case p10-status)
  edit_lines "$temp/go-test-events/bazel/$cistore/bep.json" .id.testResult '.testResult.status = "FAILED"'
  check_dir "$temp"
  check "the check refuses it" "$(is "$status" 1)"
  check "the refusal names the invocation and the terminal that disagrees with the BEP" "$(refused "$cistore" events-status)"

  echo "case: the cistore capture checked in another run"
  temp=$(cistore_case p10-other-run)
  check_dir "$temp" GITHUB_RUN_ID=48555211221 GITHUB_RUN_ATTEMPT=1
  check "the check accepts it in its own run and attempt" "$(is "$status" 0)"
  check_dir "$temp" GITHUB_RUN_ID=48555211221 GITHUB_RUN_ATTEMPT=2
  check "and refuses it in another attempt" "$(is "$status" 1)"
  check "naming the invocation and its run" "$(refused "$cistore" identity-run)"

  echo "case: an identity line whose flags or runtime identity the BEP does not hold (D21)"
  temp=$(cistore_case p10-flags)
  edit_lines "$temp/go-test-events/bazel/invocations.jsonl" true '.flags[2] = "--test_timeout=600"'
  check_dir "$temp"
  check "the check refuses another invocation's flags" "$(is "$status" 1)"
  check "naming the invocation and the BEP that is not its own" "$(refused "$cistore" identity-bep)"
  temp=$(cistore_case p10-runtime)
  edit_lines "$temp/go-test-events/bazel/invocations.jsonl" true '.runtime_id = ("0" * 64)'
  check_dir "$temp"
  check "the check refuses another runtime identity" "$(refused "$cistore" identity-bep)"
}

row_P12() {
  local workflow_file=.github/workflows/dispatch-browser.yaml selection replay lane temp
  local -a inputs
  echo "case: the real browser shard steps' selection, with Actions expression precedence"
  if ! selection=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 - "$repo/$workflow_file" << 'PY'
import json
import re
import sys
from itertools import product
from pathlib import Path

import yaml

from ci_router_outputs import Evaluator, STRING, interpolate, runs, text_of
from workflow_conditions import enclosed, expression_of, operands

document = yaml.safe_load(Path(sys.argv[1]).read_text())
shard = document["jobs"]["shard"]
steps = [step for step in shard["steps"]
         if step.get("uses") == "./.github/actions/bazel-test" and (step.get("with") or {}).get("unit") == "shard"]
if len(steps) != 2:
    raise ValueError(f"expected two shard bazel-test steps, found {len(steps)}")
changes = json.dumps({"result": "success"})
values = {"lane": {"", "full", "pull-request"}, "ci-ok-changes": {"", changes}}


def comparisons(text):
    """Collect equality classes, refusing shapes for which that partition is not exhaustive."""
    while enclosed(text):
        text = text[1:-1].strip()
    for operator in ("||", "&&"):
        parts = operands(text, operator)
        if len(parts) > 1:
            for part in parts:
                comparisons(part)
            return
    match = re.fullmatch(r"inputs\.(lane|ci-ok-changes)\s*(?:==|!=)\s*(" + STRING + ")", text, re.I)
    if not match:
        raise ValueError(f"not an input/string comparison joined by && or ||: {text!r}")
    values[match[1].lower()].add(match[2][1:-1].replace("''", "'"))


for step in steps:
    comparisons(expression_of(step["if"]).strip())
for domain in values.values():
    other = "other"
    while other.lower() in {value.lower() for value in domain}:
        other += "-"
    domain.add(other)


def evaluator(lane, changed):
    return Evaluator({"inputs": {"lane": lane, "ci-ok-changes": changed, "job": "dispatch-browser"},
                      "matrix": {"shard": shard["strategy"]["matrix"]["shard"][0]}})


def selected(lane, changed):
    return [index for index, step in enumerate(steps)
            if runs(step, evaluator(lane, changed), f"browser shard step {index + 1}")]


overlaps, unguarded = [], []
for lane, changed in product(sorted(values["lane"]), sorted(values["ci-ok-changes"])):
    chosen = selected(lane, changed)
    case = {"lane": lane, "changes": changed, "steps": [index + 1 for index in chosen]}
    if len(chosen) > 1:
        overlaps.append(case)
    if changed == "" and chosen:
        unguarded.append(case)

names = ("job", "unit", "leg", "flags", "startup-flags", "changes")


def action_inputs(step, lane):
    return {name: text_of(interpolate((step.get("with") or {}).get(name, ""), evaluator(lane, changes)))
            for name in names}


identities = {tuple(inputs[name] for name in ("job", "unit", "leg"))
              for inputs in (action_inputs(step, "full") for step in steps)}
replays = [{"lane": lane, "selected": [action_inputs(steps[index], lane) for index in selected(lane, changes)]}
           for lane in ("full", "pull-request")]
print(json.dumps({"overlaps": overlaps, "unguarded": unguarded, "identities": len(identities), "replays": replays}))
PY
  ); then
    check "the workflow conditions can be evaluated over all input equality classes" false
    printf '%s\n' "$selection"
    return
  fi
  check "no value of inputs.lane selects both real shard steps" "$(is "$(jq '.overlaps | length' <<< "$selection")" 0)"
  jq -r '.overlaps[] | "  overlap: inputs.lane=\(.lane | tojson), inputs.ci-ok-changes=\(.changes | tojson), steps=\(.steps)"' <<< "$selection"
  check "neither shard step runs without ci-ok-changes" "$(is "$(jq '.unguarded | length' <<< "$selection")" 0)"
  check "both steps write the same job, unit and matrix leg" "$(is "$(jq .identities <<< "$selection")" 1)"

  # The caller workflow is GitHub's job.workflow_file_path; only the selected step runs, in its
  # own runner temp. Its reached target and BEP/log remain the labelled stand-in cistore replay.
  cp "$repo/$workflow_file" "$ws/$workflow_file"
  while IFS= read -r replay; do
    lane=$(jq -r .lane <<< "$replay")
    check "$lane selects exactly one shard step" "$(is "$(jq '.selected | length' <<< "$replay")" 1)"
    [ "$(jq '.selected | length' <<< "$replay")" -eq 1 ] || continue
    mapfile -d '' -t inputs < <(jq -j '.selected[0] | (.job, .unit, .leg, .flags, .["startup-flags"], .changes) | ., "\u0000"' <<< "$replay")
    temp="$work/p12-$lane"
    mkdir -p "$temp"
    leg_steps "$temp" "${inputs[0]}" "${inputs[1]}" "${inputs[2]}" "${inputs[3]}" "${inputs[4]}" \
      "$data/go-test-events-149205900553/bazel/$cistore/bep.json" 0 "$workflow_file" "${inputs[5]}"
    check "$lane's selected step succeeds, including both evidence steps" "$(is "$status $keep_status $events_status" "0 0 0")"
    check "$lane runs Bazel once" "$(is "$(wc -l < "$temp/bazel-calls")" 1)"
  done < <(jq -c '.replays[]' <<< "$selection")
}

selected=("$@")
if [ "${#selected[@]}" -eq 0 ]; then
  for entry in "${ROWS[@]}"; do selected+=("${entry%% *}"); done
fi
for row in "${selected[@]}"; do
  description=
  for entry in "${ROWS[@]}"; do
    [ "${entry%% *}" != "$row" ] || description=${entry#* }
  done
  if [ -z "$description" ]; then
    echo "go-test-events-check.test.sh: no row $row" >&2
    exit 2
  fi
  echo
  echo "row $row: $description"
  pass_before=$PASS fail_before=$FAIL
  "row_$row"
  echo "row $row: $((PASS - pass_before)) passed, $((FAIL - fail_before)) failed"
done

summary "go-test-events-check and the bazel-test evidence it reads: ${selected[*]}"
