#!/usr/bin/env bash
# Tests for `go-test-step-expansion.py`'s reading of one line of a step's script: which command a
# line runs, and which shapes it refuses rather than guesses at, over lines and a fixture workflow
# written here.
#
# Only the reader. What the script makes of a command - the packages a `go test -list` names, the
# pairs two steps share, the exceptions - needs all three Go modules' test binaries built, which is
# minutes of compile and why no CI job runs that script (its own header says so). This harness
# needs no Go at all: every case is text, read as the script reads it.
#
# The cases that read this head's own go test steps (the race-docs line, the audited scripts'
# argument lists and pins, the legs, the backend count, the agreement with check-ci-filters.sh's
# TAG_RUNS) went with the cut-over of dispatch://INFRA-6699: each job of the router runs its tests
# as Bazel targets (.github/actions/bazel-test), so the head holds none of those steps, and the
# gate file and the go-legs files they read go with the filters (its plan, D16).
#
# The case that named this harness: a step whose line sets a variable before its command, or runs
# it under the memory wrapper, was refused, and the refusal stopped the whole run at exit 2 with
# no pair list at all - so the rule answered nothing about any pair while
# `RACE_MEM_LIMIT_KB=… race_memory.py go test …` stood in ci-job-envoy-go-race-docs.yaml and
# ci-job-envoy-go-docs-finalizers.yaml, a job since deleted, held
# `GODEBUG=checkfinalizers=1 go test …`; the cases below read both forms.
#
# The module is imported from the directory it lives in, the way check-ci-filters.sh imports its
# own (PYTHONPATH, no bytecode), so the code under test is the file a person runs. It needs a
# python3 with PyYAML, which the module imports.
#
# Run from anywhere: .github/scripts/go-test-step-expansion.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# py <statements> [argument ...]: the statements with the module as `ex` and the arguments in
# sys.argv[1:]. The file's name holds dashes, which no import statement can spell, so it is
# loaded by path - the file a person runs, not a copy - with PYTHONPATH naming the directory
# beside it so its own `from ci_filter_coverage import …` resolves as it does for the script.
py() {
  local statements=$1
  shift
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 -c "import importlib.util, sys
spec = importlib.util.spec_from_file_location('expansion', '$script_dir/go-test-step-expansion.py')
ex = importlib.util.module_from_spec(spec)
# @dataclass reads sys.modules for the class's own module, so register it before it executes.
sys.modules['expansion'] = ex
spec.loader.exec_module(ex)
$statements" "$@"
}

# command_of <line>: the words of the go command the line runs, space-separated.
command_of() { py 'print(" ".join(ex.go_command(sys.argv[1])[0]))' "$1"; }

# text_of <line>: the command's text, which keeps the line's own quoting.
text_of() { py 'print(ex.go_command(sys.argv[1])[1])' "$1"; }

echo "case: a plain go test line is itself"
line='go test -count=1 ./internal/dispatch/docs/'
check "its words are the command's" "$(is "$(command_of "$line")" "go test -count=1 ./internal/dispatch/docs/")"
check "its text is the line" "$(is "$(text_of "$line")" "$line")"

echo "case: a variable set before the command (the cleanup detector)"
line='GODEBUG=checkfinalizers=1 go test -v -count=1 -timeout 29m ./internal/dispatch/docs/'
check "the variable is dropped" "$(is "$(command_of "$line")" "go test -v -count=1 -timeout 29m ./internal/dispatch/docs/")"
check "the text begins at go" "$(is "$(text_of "$line")" "go test -v -count=1 -timeout 29m ./internal/dispatch/docs/")"

echo "case: two variables and the memory wrapper (the race-docs lane, under the cleanup detector)"
line='GODEBUG=checkfinalizers=1 RACE_MEM_LIMIT_KB=8388608 ../../.github/scripts/race_memory.py go test -json -race -count=1 -timeout 60m ./internal/dispatch/docs/'
check "all three are dropped" "$(is "$(command_of "$line")" "go test -json -race -count=1 -timeout 60m ./internal/dispatch/docs/")"

echo "case: more than one variable before the command"
check "each is dropped" "$(is "$(command_of 'A=1 B=2 go test ./pkg')" "go test ./pkg")"

echo "case: the wrapper's own path is read from its end, as a step writes it"
check "a deeper relative path is still the wrapper" \
  "$(is "$(command_of '../../../.github/scripts/race_memory.py go test ./pkg')" "go test ./pkg")"

echo "case: a -run pattern keeps its quoting"
line="GODEBUG=checkfinalizers=1 go test -run '^(TestOne|TestTwo)\$' ./pkg"
check "the text keeps the quotes the line wrote" \
  "$(is "$(text_of "$line")" "go test -run '^(TestOne|TestTwo)\$' ./pkg")"

echo "case: gotestsum's CI form reads as its go test"
gotestsum_jsonfile='gotestsum --jsonfile "$RUNNER_TEMP/go-test-events/natslive.sh_unit-2.jsonl"'
gotestsum_quiet="$gotestsum_jsonfile --format standard-quiet --raw-command --"
line="$gotestsum_quiet go test -json -count=1 ./pkg"
check "the prefix and its -json are dropped" "$(is "$(command_of "$line")" "go test -count=1 ./pkg")"
check "the prefix is dropped after a variable assignment" \
  "$(is "$(text_of "GODEBUG=checkfinalizers=1 $line")" "go test -count=1 ./pkg")"
line="$gotestsum_jsonfile --format standard-verbose --raw-command -- go test -json -v -run '^(TestOne|TestTwo)\$' ./pkg"
check "the verbose format keeps -v and the quoting of -run" \
  "$(is "$(text_of "$line")" "go test -v -run '^(TestOne|TestTwo)\$' ./pkg")"

echo "case: legs pipe packages into gotestsum behind xargs -r"
legs=$(py 'ex.shell = lambda script, cwd, what: "./pkg ./other"
for env in ("", "env GODEBUG=checkfinalizers=1 "):
    run = f"set -o pipefail\nprintf packages | xargs -r {env}{sys.argv[1]} go test -json -count=1"
    step = {"run": run, "working-directory": "packages/envoy"}
    steps = ex.steps_of({"fixture.yaml": {"jobs": {"legs": {"steps": [step]}}}})
    for s in steps:
        for test in ex.commands_of(s):
            print(test.text, *test.packages)' "$gotestsum_quiet")
check "the legs reader reads the same go test with and without env" \
  "$(is "$legs" $'go test -count=1 ./pkg ./other\ngo test -count=1 ./pkg ./other')"

echo "case: gotestsum near-misses are left for the caller to refuse"
line="$gotestsum_jsonfile --format standard-quiet -- go test -json ./pkg"
check "a missing --raw-command is not rewritten" "$(is "$(text_of "$line")" "$line")"
line="${gotestsum_quiet/go-test-events/other-events} go test -json ./pkg"
check "another jsonfile directory is not rewritten" "$(is "$(text_of "$line")" "$line")"
line="$gotestsum_jsonfile --format standard-quiet --raw-command go test -json ./pkg"
check "a missing -- is not rewritten" "$(is "$(text_of "$line")" "$line")"

echo "case: what it leaves for the caller to refuse"
check "a value needing the shell is left in place" \
  "$(is "$(command_of 'GOFLAGS=$EXTRA go test ./pkg')" 'GOFLAGS=$EXTRA go test ./pkg')"
check "a wrapper GO_WRAPPERS does not name is left in place" \
  "$(is "$(command_of 'timeout 60 go test ./pkg')" "timeout 60 go test ./pkg")"
check "a wrapper with no go command behind it is left in place" \
  "$(is "$(command_of '../../.github/scripts/race_memory.py --help')" "../../.github/scripts/race_memory.py --help")"
check "a bare assignment is left in place" "$(is "$(command_of 'NAME=value')" "NAME=value")"

# The one `-skip` line of this repository was daemon-go's race step, before the cut-over, and the
# space form below was reachable from it and the equals form from none, which is why this case
# holds both. The parse is what these cases hold: measured at
# b9e4127d0d78, `-skip '<pattern>'` left the pattern in the command's packages, where `go list`
# refuses it as a malformed import path and the whole run stops at exit 2 naming a `go list`
# failure rather than the flag; `-skip=<pattern>` was dropped whole, and the step was reported as
# running every test of its packages, the skipped ones included, which is the shape that makes the
# exactly-once rule wrong: a test that runs nowhere reads as covered, and one the step skips reads
# as a duplicate.
echo "case: a -skip is read rather than dropped, in either form a step may write it"
pattern='^(TestTheShippedWordsNameTheWaitingLineBand)$'
for form in "-skip '$pattern'" "-skip=$pattern"; do
  read -r in_packages retained <<<"$(py 'step = ex.Step(workflow="(a test case)", job="(a job)",
               name="(a step)", workdir="packages/envoy", script="")
text = f"go test -count=1 {sys.argv[1]} ./internal/textcheck/"
try:
    command = ex.parse_go_test(step, text, [])
except ex.Refused:
    # A refusal is no reading: it leaves the rule with nothing to say about the pattern, which is
    # the hole the two checks below are here to find. A refusal must therefore fail this case, so
    # print what neither check accepts rather than an answer one of them would take.
    print("refused refused")
else:
    # `text` is the line itself and holds the pattern whatever the parse made of it, so the
    # question is whether any field the parse writes holds it.
    parsed = {name: value for name, value in vars(command).items()
              if name not in ("step", "text", "packages", "resolved")}
    print("yes" if sys.argv[2] in command.packages else "no",
          "yes" if any(sys.argv[2] in str(value) for value in parsed.values()) else "no")' \
    "$form" "$pattern")"
  check "$form does not leave its pattern among the packages" "$(is "$in_packages" "no")"
  check "$form is kept, so the tests it skips can be subtracted" "$(is "$retained" "yes")"
done

echo "case: the step reader refuses a line it cannot read, by step and line"
# reader_refusals <root>: each refusal of the reader over the workflows under root, one per line.
reader_refusals() { py 'import pathlib
ex.ROOT = pathlib.Path(sys.argv[1])
def no_go(args, cwd, what):
    raise AssertionError(f"{what}: the reader ran {args}")
ex.go = no_go
ex.shell = lambda script, cwd, what: "(not-run)"
try:
    steps = ex.steps_of(ex.documents())
except ex.Refused as refusal:
    print(refusal)
    raise SystemExit
if not steps:
    print("no go test step")
for step in steps:
    try:
        ex.commands_of(step)
    except ex.Refused as refusal:
        print(refusal)' "$1"; }
fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
mkdir -p "$fixture/.github/workflows"
printf 'jobs:\n  envoy-go:\n    uses: ./.github/workflows/ci-job-envoy-go.yaml\n' >"$fixture/.github/workflows/ci.yaml"
cat >"$fixture/.github/workflows/ci-job-envoy-go.yaml" <<'EOF'
jobs:
  envoy-go:
    steps:
      - name: Time-box the tests
        run: timeout 60 go test ./internal/bus/
        working-directory: packages/envoy
EOF
check "a line the reader cannot read is refused, by step and line" \
  "$(is "$(reader_refusals "$fixture")" ".github/workflows/ci-job-envoy-go.yaml's envoy-go / Time-box the tests: this script cannot read \`timeout 60 go test ./internal/bus/\`")"

summary "go-test-step-expansion.py reads a go command behind the variables and wrapper a step writes"
