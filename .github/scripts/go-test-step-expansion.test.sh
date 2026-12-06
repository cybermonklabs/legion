#!/usr/bin/env bash
# Tests for the reading `go-test-step-expansion.py` takes of a step's script, which is
# go_test_steps.py's, the step reader it imports and the test-reach search reads its steps with:
# which command a line runs, and which shapes the reader refuses rather than guesses at; that it
# reads every `go test` step of this head's workflows the script picks; that each script
# AUDITED_SCRIPTS reads still has the SHA-256 its entry pins; and that the script and
# check-ci-filters.sh's TAG_RUNS rule read every step that is an audited script alike.
#
# Only the reader, the pins and that agreement. What the script makes of a command - the packages a
# `go test -list` names, the pairs two steps share, the exceptions - needs all three Go modules'
# test binaries built, which is minutes of compile and why no CI job runs that script (its own
# header says so). This harness needs no Go at all: every case is text, read as the script reads
# it, or a file's hash.
#
# The case that named this harness: a step whose line sets a variable before its command, or runs
# it under the memory wrapper, is read as the go command behind them, since a refusal stops the
# whole run at exit 2 with no pair list at all, and the rule then answers nothing about any pair.
# The race-docs legs pipe their lister into such a line, `xargs -r env RACE_MEM_LIMIT_KB=…
# go-test.sh --race-memory go test … -exec 'env GODEBUG=checkfinalizers=1' …`, which the cases
# below read.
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

# py <statements> [argument ...]: the statements with the module as `ex`, the step reader it
# imports as `reader`, and the arguments in sys.argv[1:]. The script's name holds dashes, which no
# import statement can spell, so it is loaded by path - the file a person runs, not a copy - with
# PYTHONPATH naming the directory beside it so its own `from go_test_steps import …` resolves as
# it does for the script.
py() {
  local statements=$1
  shift
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 -c "import importlib.util, sys
import go_test_steps as reader
spec = importlib.util.spec_from_file_location('expansion', '$script_dir/go-test-step-expansion.py')
ex = importlib.util.module_from_spec(spec)
spec.loader.exec_module(ex)
$statements" "$@"
}

# command_of <line>: the words of the go command the line runs, space-separated.
command_of() { py 'print(" ".join(reader.go_command(sys.argv[1])[0]))' "$1"; }

# text_of <line>: the command's text, which keeps the line's own quoting.
text_of() { py 'print(reader.go_command(sys.argv[1])[1])' "$1"; }

# steps_read <script>: the packages of each go test the reader reads in a step that runs the
# script, each lister answered with ./pkg/, or the reader's refusal.
steps_read() { py 'step = reader.Step(workflow="(a test case)", job="(a job)", name="(a step)", workdir="packages/envoy",
                   script=sys.argv[1])
try:
    print("; ".join(" ".join(command.packages) for command in reader.commands_of(step, lambda _step, _text: "./pkg/")))
except reader.Refused as refusal:
    print(refusal)' "$1"; }

# piped_text_of <command>: the text of the one go test the reader reads in a step that pipes a
# lister into `xargs <command>`, or the reader's refusal.
piped_text_of() { py 'step = reader.Step(workflow="(a test case)", job="(a job)", name="(a step)", workdir="packages/envoy",
                   script="go list ./... | xargs " + sys.argv[1])
try:
    command, = reader.commands_of(step, lambda _step, _text: "./pkg/")
    print(command.text)
except reader.Refused as refusal:
    print(refusal)' "$1"; }

echo "case: a plain go test line is itself"
line='go test -count=1 ./internal/dispatch/docs/'
check "its words are the command's" "$(is "$(command_of "$line")" "go test -count=1 ./internal/dispatch/docs/")"
check "its text is the line" "$(is "$(text_of "$line")" "$line")"

echo "case: a variable set before the command"
line='RACE_MEM_LIMIT_KB=8388608 go test -v -count=1 -timeout 29m ./internal/dispatch/docs/'
check "the variable is dropped" "$(is "$(command_of "$line")" "go test -v -count=1 -timeout 29m ./internal/dispatch/docs/")"
check "the text begins at go" "$(is "$(text_of "$line")" "go test -v -count=1 -timeout 29m ./internal/dispatch/docs/")"

echo "case: the cleanup detector rides on -exec, and its value is no package"
line="go test -count=1 -exec 'env GODEBUG=checkfinalizers=1' -timeout 10m -run '^(TestOne|TestTwo)\$' ./internal/dispatch/docs"
check "the line is the command, with nothing dropped" "$(is "$(text_of "$line")" "$line")"
check "the -exec value is no package, and -run and the package are read past it" \
  "$(is "$(py 'step = reader.Step(workflow="(a test case)", job="(a job)", name="(a step)", workdir="packages/envoy", script="")
command = reader.parse_go_test(step, sys.argv[1], [])
print(" ".join(command.packages), command.run)' "$line")" \
    "./internal/dispatch/docs ^(TestOne|TestTwo)\$")"

echo "case: the variable and the memory wrapper before the command, and the detector on -exec (the race-docs lane)"
line="env RACE_MEM_LIMIT_KB=8388608 ../../.github/scripts/go-test.sh --race-memory go test -race -count=1 -exec 'env GODEBUG=checkfinalizers=1' -timeout 60m"
# The lane pipes its lister into this line, since xargs runs a program and not a shell. The reader
# reads past an `env` behind an xargs alone, and refuses the same line where no xargs runs it.
check "behind xargs, the env, the variable, the wrapper and its option are dropped" \
  "$(is "$(piped_text_of "$line")" "go test -race -count=1 -exec 'env GODEBUG=checkfinalizers=1' -timeout 60m")"
check "without the env, the variable, the wrapper and its option are dropped on a line of its own" \
  "$(is "$(command_of "${line#env }")" "go test -race -count=1 -exec 'env GODEBUG=checkfinalizers=1' -timeout 60m")"
check "on a line of its own, where no xargs runs the env, the line is refused, by step and line" \
  "$(is "$(steps_read "$line ./pkg/")" "(a test case)'s (a job) / (a step): this reader cannot read \`$line ./pkg/\`")"

echo "case: more than one variable before the command"
check "each is dropped" "$(is "$(command_of 'A=1 B=2 go test ./pkg')" "go test ./pkg")"

echo "case: the wrapper's own path is read from its end, as a step writes it"
check "a deeper relative path is still the wrapper" \
  "$(is "$(command_of '../../../.github/scripts/go-test.sh go test ./pkg')" "go test ./pkg")"

echo "case: a -run pattern keeps its quoting"
line="RACE_MEM_LIMIT_KB=8388608 go test -run '^(TestOne|TestTwo)\$' ./pkg"
check "the text keeps the quotes the line wrote" \
  "$(is "$(text_of "$line")" "go test -run '^(TestOne|TestTwo)\$' ./pkg")"

echo "case: a harness pool start reads as the command it queues"
pool=../../.github/scripts/harness-pool.sh
line="GODEBUG=checkfinalizers=1 $pool start docs ../../.github/scripts/go-test.sh go test -count=1 ./pkg"
check "a variable, the pool's start and its name and the wrapper are dropped" \
  "$(is "$(command_of "$line")" "go test -count=1 ./pkg")"
check "the optional minutes and a quoted name are dropped" \
  "$(is "$(command_of "$pool start --minutes 15 'plain tests' go test ./pkg")" "go test ./pkg")"
check "a queued command that is no go command is what the line runs" \
  "$(is "$(command_of "$pool start check printf ok")" "printf ok")"
check "a start with --minutes and no number is left whole" \
  "$(is "$(command_of "$pool start --minutes plain go test ./pkg")" "$pool start --minutes plain go test ./pkg")"

echo "case: a pooled step yields its go tests and passes over the wait"
check "the two queued go tests are read, and the wait, with or without exec, runs no test" \
  "$(is "$(steps_read "$pool start plain go test ./pkg/
GODEBUG=checkfinalizers=1 $pool start docs ../../.github/scripts/go-test.sh go test -count=1 ./docs/
$pool wait --allow-none
exec $pool wait")" "./pkg/; ./docs/")"

echo "case: what it leaves for the caller to refuse"
check "a value needing the shell is left in place" \
  "$(is "$(command_of 'GOFLAGS=$EXTRA go test ./pkg')" 'GOFLAGS=$EXTRA go test ./pkg')"
check "a wrapper GO_WRAPPERS does not name is left in place" \
  "$(is "$(command_of 'timeout 60 go test ./pkg')" "timeout 60 go test ./pkg")"
check "a wrapper with no go command behind it is left in place" \
  "$(is "$(command_of '../../.github/scripts/go-test.sh --help')" "../../.github/scripts/go-test.sh --help")"
check "a bare assignment is left in place" "$(is "$(command_of 'NAME=value')" "NAME=value")"

# The test-reach search reads every step with go_test_steps.py's reader, and a `go test` that
# reader passed over would be a test the search reads as run by no step, or as run where it is
# not. A line whose command behind `| xargs` is no go test, and a line that chains a command that
# could start one to a go command that runs no test, are each refused, by step and line; a go
# command that chains only a command starting no go is passed over, as such a line alone is.
echo "case: go_test_steps' reader refuses a go test it would otherwise pass over"
check "a go test behind another command xargs runs is refused, by step and line" \
  "$(is "$(steps_read 'go list ./... | xargs timeout 60 go test -count=1')" \
    "(a test case)'s (a job) / (a step): \`timeout 60 go test -count=1\`, what \`go list ./... | xargs timeout 60 go test -count=1\` pipes into xargs, is no go test this reader reads")"
check "a go command that runs no test behind xargs is refused" \
  "$(is "$(steps_read 'go list ./... | xargs go vet')" \
    "(a test case)'s (a job) / (a step): \`go vet\`, what \`go list ./... | xargs go vet\` pipes into xargs, is no go test this reader reads")"
check "a go test chained to a go vet is refused, by step and line" \
  "$(is "$(steps_read 'go vet ./... && go test ./internal/bus/')" \
    "(a test case)'s (a job) / (a step): \`go vet ./... && go test ./internal/bus/\` chains to its \`go vet\` a command that may start a go test, which this reader does not read")"
check "a go vet that chains only an echo is passed over, and the go test on the next line read" \
  "$(is "$(steps_read $'go vet ./... && echo vetted\ngo test ./internal/bus/')" "./internal/bus/")"
check "a go test behind xargs is read, with the packages its lister printed" \
  "$(is "$(steps_read 'go list ./... | xargs go test -count=1')" "./pkg/")"

echo "case: the step whose line this harness exists for is read as ci.yaml writes it"
file=.github/workflows/ci-job-envoy-go-race-docs.yaml
# Its go test is behind an xargs: the step pipes go_legs.py's lines into `env NAME=value …
# go-test.sh --race-memory go test …`, so the reading is the xargs command with the env, the
# variables, the wrapper and its option dropped. Each run: of the file that pipes into xargs is
# read whole, as the file writes it, with its lister answered with ./pkg/.
found=$(py 'import pathlib, yaml
document = yaml.safe_load(pathlib.Path(ex.ROOT / sys.argv[1]).read_text())
piped = [reader.Step(workflow=sys.argv[1], job=job, name=step.get("name", "(a step)"),
                     workdir=ex.step_workdir(document, body, step), script=step["run"])
         for job, body in document["jobs"].items() for step in body["steps"]
         if any(reader.XARGS.match(line.strip()) for line in step.get("run", "").splitlines())]
print(sum(command.text.startswith("go test ") for step in piped
          for command in reader.commands_of(step, lambda _step, _text: "./pkg/")))' "$file")
check "$file pipes into a go test line this reader reads, under its variables and its wrapper" "$(is "$found" "1")"

# The one `-skip` line of this repository is daemon-go's race step, and the rule expands
# packages/daemon now, so the space form below is reachable from a real step and the equals form
# from none, which is why this case holds both. The parse is what these cases hold: measured at
# b9e4127d0d78, `-skip '<pattern>'` left the pattern in the command's packages, where `go list`
# refuses it as a malformed import path and the whole run stops at exit 2 naming a `go list`
# failure rather than the flag; `-skip=<pattern>` was dropped whole, and the step was reported as
# running every test of its packages, the skipped ones included, which is the shape that makes the
# exactly-once rule wrong: a test that runs nowhere reads as covered, and one the step skips reads
# as a duplicate.
echo "case: a -skip is read rather than dropped, in either form a step may write it"
pattern='^(TestTheShippedWordsNameTheWaitingLineBand)$'
for form in "-skip '$pattern'" "-skip=$pattern"; do
  read -r in_packages retained <<<"$(py 'step = reader.Step(workflow="(a test case)", job="(a job)",
               name="(a step)", workdir="packages/envoy", script="")
text = f"go test -count=1 {sys.argv[1]} ./internal/textcheck/"
try:
    command = reader.parse_go_test(step, text, [])
except reader.Refused:
    # A refusal is no reading: it leaves the rule with nothing to say about the pattern, which is
    # the hole the two checks below are here to find. A refusal must therefore fail this case, so
    # print what neither check accepts rather than an answer one of them would take.
    print("refused refused")
else:
    # `text` is the line itself and holds the pattern whatever the parse made of it, so the
    # question is whether any field the parse writes holds it.
    parsed = {name: value for name, value in vars(command).items() if name not in ("step", "text", "packages")}
    print("yes" if sys.argv[2] in command.packages else "no",
          "yes" if any(sys.argv[2] in str(value) for value in parsed.values()) else "no")' \
    "$form" "$pattern")"
  check "$form does not leave its pattern among the packages" "$(is "$in_packages" "no")"
  check "$form is kept, so the tests it skips can be subtracted" "$(is "$retained" "yes")"
done

# Two steps run database-skips.sh, each through an xargs argument list its entry reads: envoy-go's
# unit step, whose legs pipe go_legs.py's packages into it, and envoy-go-race-api's race step,
# whose legs pipe their group's -run and the API package into it. Each step is read out of the file
# that holds it, in the directory GitHub runs it from, so the case holds the entry to the steps as
# written; an argument list the entry does not list is refused, since what the script runs then is
# a reading nobody made.
echo "case: a step that runs an audited script is read through its entry, by its argument list"
read_audited() { py 'import pathlib, yaml
document = yaml.safe_load(pathlib.Path(ex.ROOT / sys.argv[1]).read_text())
found = [(job, step) for job in document["jobs"].values() for step in job["steps"]
         if step.get("name") == sys.argv[2]]
job, step = found[0]
try:
    read = ex.audited_step(sys.argv[1], "(a job)", sys.argv[2], ex.step_workdir(document, job, step),
                           step["run"] + sys.argv[3])
except ex.Refused:
    print("refused")
else:
    print("none" if read is None else f"{read.workdir} {read.script}")' "$@"; }
unit_listing=$(py 'import audited_scripts
print("packages/envoy set -o pipefail\npython3 ../../.github/scripts/go_legs.py packages/envoy envoy-go "
      "${{ matrix.leg }} ${{ strategy.job-total }} | xargs -r go test -count=1 -skip " + audited_scripts.UNIT_SKIP + " -timeout 20m")')
check "envoy-go's unit legs pipe go_legs.py's packages into the counter's go test, less the fixture's, the backend count's, the alone rows', the pmdoc differential's and the airlock model comparisons' tests" \
  "$(is "$(read_audited .github/workflows/ci-job-envoy-go.yaml "Unit test envoy Go package" "")" "$unit_listing")"
check "the unit legs' step with one more argument, which the entry's xargs does not list, is refused" \
  "$(is "$(read_audited .github/workflows/ci-job-envoy-go.yaml "Unit test envoy Go package" " --race")" "refused")"
# The API's legs pipe their packages and their group's -run into the counter, through the same
# entry's xargs argument lists, with the -race the counter spells `--race` handed to go_legs.py.
api_listing=$(py 'print("packages/envoy set -o pipefail\npython3 ../../.github/scripts/go_legs.py packages/envoy envoy-go-race-api "
      "${{ matrix.leg }} ${{ strategy.job-total }} -race | xargs -r go test -count=1 -race -timeout 70m")')
check "envoy-go-race-api's legs pipe go_legs.py's group and package into the counter's go test under -race" \
  "$(is "$(read_audited .github/workflows/ci-job-envoy-go-race-api.yaml "Race-test the Dispatch API" "")" "$api_listing")"
check "the API legs' step with one more argument, which the entry's xargs does not list, is refused" \
  "$(is "$(read_audited .github/workflows/ci-job-envoy-go-race-api.yaml "Race-test the Dispatch API" " --count-the-world")" "refused")"

# envoy-go's "Count the store-form rows on each backend" runs backend-count.sh from the
# repository root and holds no `go test` of its own, so until AUDITED_SCRIPTS read that script
# the reader skipped the step, and the second run of its five tests (both packages also run whole
# in other steps of the job) was in neither verdict: O15 of dispatch://INFRA-1408. The step is
# read here as the verdicts read it, out of every step of this head. The count runs them in the
# same job, env and build as the steps that run their packages whole, so those steps skip them
# and the count is their one run: the second check holds each to the one step that skips it, read
# as the first case below reads, with no command run.
echo "case: envoy-go's backend count is read as the go test its five tests run in"
check "the step runs its five tests in its two packages, from packages/envoy" \
  "$(is "$(py 'found = [step for step in ex.steps_of(ex.documents()) if step.key ==
         (".github/workflows/ci-job-envoy-go.yaml", "Count the store-form rows on each backend")]
if not found:
    print("not read")
else:
    command, = ex.commands_of(found[0], ex.answer)
    print(command.step.workdir, " ".join(command.packages), command.run)')" \
    "packages/envoy ./cmd/cipher/ ./internal/cipher/api/ ^(TestEverySecretFormNamesTheSourceItUses|TestNoSecretFormAsksTheBrokerForACredential|TestUseCommandOutsideASessionReachesTheMachineSource|TestTheChainSkipsAbsenceAndStopsOnABrokenSource|TestSettingsNameTheGoogleExchangeAudienceOnEitherStore)\$")"
check "every unit leg skips all five, the four of cmd/cipher and the one of internal/cipher/api" \
  "$(is "$(py 'import audited_scripts
ex.shell = lambda script, cwd, what: "(not-run)"
steps = {step.row: step for step in ex.steps_of(ex.documents())
         if step.key == (".github/workflows/ci-job-envoy-go.yaml", "Unit test envoy Go package") and step.row}
skipping = {name: {test for command in ex.commands_of(step, ex.answer) for test in ex.skip_names(command.skip) or ()}
            for name, step in steps.items()}
print(len(steps), " ".join(test + ":" + str(sum(test in tests for tests in skipping.values()))
                           for test in audited_scripts.BACKEND_COUNT_TESTS))')" \
    "6 TestEverySecretFormNamesTheSourceItUses:6 TestNoSecretFormAsksTheBrokerForACredential:6 TestUseCommandOutsideASessionReachesTheMachineSource:6 TestTheChainSkipsAbsenceAndStopsOnABrokenSource:6 TestSettingsNameTheGoogleExchangeAudienceOnEitherStore:6")"

# The script stops at exit 2 on the first step it cannot read, and it runs by hand, so nothing
# told the pull request that made a step unreadable: #4319 moved the skips step behind
# database-skips.sh, #2856 edited that script past its pin, and each time the next by-hand run
# ended with no verdict. This case reads every go test step of this head's ci.yaml and the
# workflows its jobs call, as expansion() does, and fails naming each step the reader refuses and
# why. It runs no command: `go`, which only the listings call, is replaced by a failure, and
# `shell`, which the script's answer runs a step's `go list … | xargs` lister and its
# go-tagged-tests.sh call with, by a stand-in word, since what those print is the go command's
# answer and not the step's text. Two fixtures, each a step the reader must refuse, show the case
# can fail: the repository both the script and the reader read is the fixture's, the reader's
# because it reads an audited script's digest under its own ROOT. The last case holds each
# workflow the reader reads to this gate's declared reads, so the pull request that edits one
# runs this case.
echo "case: the step reader refuses no go test step of this head"
# reader_refusals <root>: each refusal of the reader over the workflows under root, one per line.
reader_refusals() { py 'import pathlib
ex.ROOT = reader.ROOT = pathlib.Path(sys.argv[1])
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
        ex.commands_of(step, ex.answer)
    except ex.Refused as refusal:
        print(refusal)' "$1"; }
refusals=$(reader_refusals "$repo")
check "every go test step is read${refusals:+; refused: $refusals}" "$(is "$refusals" "")"
fixture=$(mktemp -d)
trap 'rm -rf "$fixture"' EXIT
mkdir -p "$fixture/.github/workflows" "$fixture/packages/envoy/scripts"
printf 'jobs:\n  envoy-go:\n    uses: ./.github/workflows/ci-job-envoy-go.yaml\n' >"$fixture/.github/workflows/ci.yaml"
# The fixture's legs job is this head's own, its unit step alone, so the step's text is the one the
# entry's xargs reads and the refusal can only be the script's moved text.
(cd "$repo" && python3 -c 'import sys, yaml
legs = yaml.safe_load(open(".github/workflows/ci-job-envoy-go.yaml"))["jobs"]["envoy-go-legs"]
step = next(s for s in legs["steps"] if s.get("name") == "Unit test envoy Go package")
yaml.safe_dump({"jobs": {"envoy-go-legs": {"strategy": {"matrix": {"leg": [1]}}, "steps": [step]}}},
               open(sys.argv[1], "w"), width=100000)' "$fixture/.github/workflows/ci-job-envoy-go.yaml")
skips=packages/envoy/scripts/database-skips.sh
{ cat "$repo/$skips"; echo '# an edit after the reading its pin is of'; } >"$fixture/$skips"
check "a step whose script has moved past its pin is refused, by step and reason" \
  "$(contains "$(reader_refusals "$fixture")" "^\.github/workflows/ci-job-envoy-go\.yaml's envoy-go-legs / Unit test envoy Go package (leg 1): $skips has SHA-256 ")"
cat >"$fixture/.github/workflows/ci-job-envoy-go.yaml" <<'EOF'
jobs:
  envoy-go:
    steps:
      - name: Time-box the tests
        run: timeout 60 go test ./internal/bus/
        working-directory: packages/envoy
EOF
check "a line the reader cannot read is refused, by step and line" \
  "$(is "$(reader_refusals "$fixture")" ".github/workflows/ci-job-envoy-go.yaml's envoy-go / Time-box the tests: this reader cannot read \`timeout 60 go test ./internal/bus/\`")"

# AUDITED_SCRIPTS holds a person's reading of each script, pinned by its SHA-256, and the script
# refuses a step whose script's text has moved on. The script runs by hand, so nothing else tells
# the pull request that edits an audited script: #2856 changed database-skips.sh's
# EXPECTED_SKIPS, the pin went stale, and the next by-hand run ended at exit 2 with no verdict.
# The go_test_step_expansion_test filter, which the changes job computes from this harness's gate
# (.github/ci-gates/test.go_test_step_expansion_test.py), names each audited script, so this case
# runs on that pull request. It also holds each audited script, and each workflow the step reader
# reads, to the reads that gate declares, so a new AUDITED_SCRIPTS entry or called workflow fails
# here until its file selects this harness. Both lists are read into variables first: a failed
# read then stops the harness under `set -e`, where a process substitution's failure would leave
# the loop with nothing to check.
echo "case: each script AUDITED_SCRIPTS reads still has the text its entry was read from"
pins=$(py 'import audited_scripts
for path, audited in audited_scripts.AUDITED_SCRIPTS.items(): print(path + "\t" + audited.sha256)')
check "AUDITED_SCRIPTS names at least one script" "$(is "$([ -n "$pins" ] && echo yes || echo no)" yes)"
declared=$(cd "$repo" && py 'import ci_job_reads
print("\n".join(read.glob for gate in ci_job_reads.GATES
                if gate.filter == "go_test_step_expansion_test" for read in gate.reads))')
while IFS=$'\t' read -r path pinned; do
  actual=$(sha256sum "$repo/$path" | cut -d' ' -f1)
  check "$path has its entry's SHA-256 (read the script again, then update its AuditedScript entry in .github/scripts/audited_scripts.py)" \
    "$(is "$actual" "$pinned")"
  check "$path is among the reads the go_test_step_expansion_test gate declares (add it to .github/ci-gates/test.go_test_step_expansion_test.py)" \
    "$(is "$(grep -Fxq -- "$path" <<<"$declared" && echo yes || echo no)" yes)"
done <<<"$pins"
unread=$(py 'import workflow_paths
globs = sys.argv[1].splitlines()
print(" ".join(path for path in ex.documents()
               if not any(workflow_paths.glob_regex(glob).fullmatch(path) for glob in globs)))' "$declared")
check "each workflow the step reader reads is among those reads${unread:+ (add it to .github/ci-gates/test.go_test_step_expansion_test.py): $unread}" \
  "$(is "$unread" "")"

echo "case: both envoy lanes run in legs, and the reader reads every leg, keyed on its step"
# Each leg is a job of its own with its row's values written in, so each is read apart; and each
# runs a share of one step's tests, so each is keyed on the step's own name, which is what an
# EXCEPTIONS entry declares (the document service's pair with envoy-go's plain race-impossible
# step among them). The API's legs name no `go test` of their own: they pipe into the skip
# counter, and the reader must still yield them.
rows=$(py 'steps = ex.steps_of(ex.documents())
for name in ("Race-test the Dispatch API", "Race-test the document service"):
    found = [s for s in steps if s.name == name]
    print(name, len(found), ",".join(sorted(s.row for s in found)), len({s.key for s in found}))')
check "the API's three legs are read, one step" \
  "$(contains "$rows" '^Race-test the Dispatch API 3 leg 1,leg 2,leg 3 1$')"
check "the document service's three legs are read, one step" \
  "$(contains "$rows" '^Race-test the document service 3 leg 1,leg 2,leg 3 1$')"
stale=$(py 'import go_test_step_exceptions
keys = {s.key for s in ex.steps_of(ex.documents())}
print(" ".join(sorted(f"{w}:{n}" for e in go_test_step_exceptions.EXCEPTIONS for (w, n) in e.steps if (w, n) not in keys)) or "none")')
check "every EXCEPTIONS entry names steps the reader yields, so none is left unable to match" "$(is "$stale" "none")"

# Two tools read what a step that is an audited script runs: this one (go_test_steps' audited_step,
# which the verdicts read every step through) and check-ci-filters.sh's TAG_RUNS rule (step_go_lines). Each
# asks audited_scripts.reading_of whether a run: is such a script, and #5812 found what happens when
# they ask two different matchers instead: TAG_RUNS read a run from outside the script's module,
# and every legs step's xargs form, as naming no script, so a tag step run that way passed it with
# no entry and was told to drop the one it had. This case holds the two call sites to the same
# reading of every run: step of this head, read from the same text: the same refusal, or the same
# go test lines, whether the run: is an audited script or not. Both sides are cut to their go test
# lines here, so what the case compares is which reading each takes, not how much of it each
# returns. A script whose text has moved past its digest is the case above's to report, and is
# passed over here. Three steps written here show it can fail where it must: the natslive script
# run from the repository root, which both read as the entry's go test; the same script with an
# argument list no entry reads, which both refuse; and the unit legs' xargs form run from the root,
# outside the module its lister must run in, refused by both. Before reading_of, TAG_RUNS read each
# of the three as naming no script, and so read three real steps unlike this tool: the backend
# count, run from the root, and both legs steps. The case also names the real steps it read
# through an entry, so a reading of none is not a pass, and holds each of them to the steps the
# verdicts' own steps_of yields: steps_of decides which steps reach audited_step at all, with
# audited_scripts.names_audited, so a narrower test there would skip a step TAG_RUNS reads, and
# only that last check would see it.
echo "case: this tool and TAG_RUNS read every step that is an audited script alike"
agreement=$(py 'import ci_filter_coverage as cfc
from audited_scripts import Unreadable
def lines(text):
    return [line for line in cfc.script_lines(text) if cfc.TAG_RUN_TEST.search(line)]
def both(path, document, job, body, step):
    name = step.get("name") or "(a step)"
    try:
        read = ex.audited_step(path, job, name, cfc.step_workdir(document, body, step), step["run"])
        expansion = lines(step["run"] if read is None else read.script)
    except ex.Refused as refusal:
        if " has SHA-256 " in str(refusal):
            return None, None
        read, expansion = None, "refused"
    try:
        tag_runs = [line for line in cfc.step_go_lines(document, body, step) if cfc.TAG_RUN_TEST.search(line)]
    except Unreadable:
        tag_runs = "refused"
    if expansion != tag_runs:
        print(f"disagree: {path} {job} / {name}: this tool {expansion!r}, TAG_RUNS {tag_runs!r}")
    return read, expansion
audited = []
for path, document in ex.documents().items():
    for job, body in (document.get("jobs") or {}).items():
        for step in (body or {}).get("steps") or []:
            if step.get("run"):
                read, _ = both(path, document, job, body, step)
                if read is not None:
                    audited.append((path, step.get("name")))
print("audited: " + "; ".join(sorted(name for _, name in audited)))
yielded = {step.key for step in ex.steps_of(ex.documents())}
print("unyielded: " + (" ".join(sorted(f"{path}:{name}" for path, name in audited if (path, name) not in yielded)) or "none"))
unit = next(step for step in ex.documents()[".github/workflows/ci-job-envoy-go.yaml"]["jobs"]["envoy-go-legs"]["steps"]
            if step.get("name") == "Unit test envoy Go package")
for label, run in (("root", "packages/envoy/infra/scripts/natslive.sh ./core ./seed ./gcp"),
                   ("other arguments", "scripts/natslive.sh ./core"),
                   ("xargs from the root", unit["run"].replace("scripts/database-skips.sh", "packages/envoy/scripts/database-skips.sh"))):
    workdir = {"other arguments": "packages/envoy/infra"}.get(label)
    step = {"name": label, "run": run, **({"working-directory": workdir} if workdir else {})}
    _, expansion = both("(written here)", {}, "job", {}, step)
    print(f"{label}: " + (expansion if isinstance(expansion, str) else " | ".join(expansion)))')
disagreements=$(grep '^disagree' <<<"$agreement" || true)
check "the two read every step alike${disagreements:+; $(tr '\n' ' ' <<<"$disagreements")}" \
  "$(is "$disagreements" "")"
for name in "Count the store-form rows on each backend" "Live tests of envoy-infra against nats-server (natslive)" \
  "Race-test the Dispatch API" "Unit test envoy Go package" "Unit test envoy-infra"; do
  check "and it read \"$name\" through its entry" "$(contains "$(grep '^audited: ' <<<"$agreement")" "$name")"
done
check "and every step read through an entry is one the verdicts' steps_of yields" \
  "$(contains "$agreement" '^unyielded: none$')"
check "the natslive script run from the repository root is the entry's go test to both" \
  "$(contains "$agreement" '^root: go test -count=1 -timeout 25m -tags natslive -run "$pattern" "$pkg"$')"
check "the same script with an argument list no entry reads is refused by both" \
  "$(contains "$agreement" '^other arguments: refused$')"
check "the unit legs' xargs form run from the root is refused by both" \
  "$(contains "$agreement" '^xargs from the root: refused$')"

summary "go-test-step-expansion.py reads a go command behind the variables and wrapper a step writes"
