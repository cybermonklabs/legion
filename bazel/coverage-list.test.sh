#!/usr/bin/env bash
# Tests for bazel/coverage-list.py, the comparison that says no test is lost: each of the five
# shapes of a run's record parses to the tests it holds, the steps of a job's log list the tests no
# artifact holds (a go test without -json, a Bun file with no test case, a Lake library, a harness
# a step runs by its path), a Go run keeps every tag it ran under, a record it cannot read fails the
# list and names it, a BEP file of a run under Bazel lists the tests of the targets its legs ran
# under the race flag and tags they ran with (a wrapper's as its inner's), the head's graph puts
# each test in the unit of its class and holds what each wrapper runs (a deadline's src, a Go
# wrapper's inner test, a service owner's inner test or harness, and an owner whose inner the graph
# lacks fails), each job of ci.yaml a merge group runs that runs no unit holds the tests its own
# steps run, and --compare passes when every test is held, fails naming a test no target of a unit
# holds, and lists a test the head deleted with its reason.
#
# The fixtures under testdata/coverage-list/ (not testdata/coverage/, a name .gitignore leaves out)
# are captured from the real systems and trimmed (no file over 100 KB; each file's lines are the
# captured ones, a subset):
#   run/  a merge-group run of ci.yaml before Bazel chose the jobs' work:
#         jobs-steps.json   `gh api 'repos/cybermonklabs/legion/actions/runs/46755317678/jobs?
#                           filter=latest&per_page=100' --paginate`, six of its jobs' objects whole,
#                           split over two pages as --paginate writes them;
#         go-test-events-*  `gh run download 46755317678 -p 'go-test-events-*'`: envoy-smoke's
#                           container-smoke.jsonl whole, and envoy-infra-build's race-unit file
#                           cut to the events of two packages;
#         bun-test-reports-*  `-p 'bun-test-reports-*'`: two reports of test / test with their
#                           .run and .exit, and one of envoy-session-stall from a package's
#                           directory;
#         harness-times-*   `-p 'harness-times-*'`: test / test's pool, its .name, .exit, .seconds
#                           and judged;
#         unittest-step.log.txt, lake-step.log.txt  `gh run view --job <id> --log`, the unittest
#                           step of test / test and the lake build step of airlock-lean (record
#                           below names them *.log again, as --from-run reads them).
#   daily/  the first scheduled run of ci.yaml, 47174138196: the records of the tests
#         a run's artifacts alone leave out or mislabel:
#         jobs-steps.json   as run/'s, five jobs' objects whole over two pages, but for
#                           envoy-go-checks' step 63, a harness since deleted, cut from it;
#         go-test-events-144511173294/forced-order-XzdmfR.jsonl  envoy-go-race (leg 6)'s
#                           forced-order.sh run (-tags odatrace -race), whole;
#         bun-test-reports-144511173324/  envoy-client's reports test.xml (two of its files) and
#                           long.xml (one), with their .run and .exit;
#         step-models-chain.log.txt  its `go test -tags e2e` step, which writes no events file;
#         envoy-client.log.txt  its step of the two bun_test_run.py runs, with the headers of the
#                           reports' files and of transport-input-types.test.ts, which holds no
#                           test case and so no report names;
#         envoy-e2e-local.log.txt, envoy-go-checks.log.txt  steps that run a harness by its path,
#                           and one that only names one, as a harness pool's arguments.
#   bep/  a pull-request run (`gh run download 47158748266 -p 'bazel-bep-text-checks-*'`): the
#         two legs of text-checks, each bep.json cut to its started event, its
#         canonical command line and its testResult events (the text-checks leg's for six of its
#         targets), each placed where a test leg's artifact holds its ordinary run
#         (bazel-bep-<job>-<leg>/ordinary/bep.json, .github/scripts/ci-leg.sh): the text-checks leg
#         as test-arm64's leg 1, the repository-walks leg (run under --config=race) as
#         test-x86_64's leg 1; query.jsonl, `bazel query --output=streamed_jsonproto` of those
#         targets at the head, each rule cut to its name, rule class, srcs, data and args.
# The checkouts each case reads (go.mod files, Go and Python test files, .bazelrc, ci.yaml) are
# written here by hand, under $TMPDIR (mktemp -d honours it), never /tmp by name, and so are the
# graphs of the wrapper and native cases. A stand-in Bazel answers each query from a fixture, so
# nothing here reaches Bazel or the network.
#
# Run from anywhere: bazel/coverage-list.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tool="$script_dir/coverage-list.py"
data="$script_dir/testdata/coverage-list"
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../.github/scripts/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT

tab=$'\t'

# has <text> <line>: true when the text holds the line whole.
has() { grep -qxF -- "$2" <<<"$1" && echo true || echo false; }
# lacks <text> <regex>: true when no line of the text matches.
lacks() { grep -q -- "$2" <<<"$1" && echo false || echo true; }
# count <text> <regex>: the lines that match.
count() { grep -c -- "$2" <<<"$1" || true; }

# --------------------------------------------------------------------------------- --from-run

# The checkout the run's Go packages are read against: two modules, the smoke package's tests
# behind //go:build smoke, pulumitest's untagged but for one behind the GOOS and GOARCH names the
# toolchain sets itself, a .bazelrc that configures the smoke tag, and airlock's lakefile.
root="$work/root-run"
mkdir -p "$root/packages/envoy/internal/smoke" "$root/packages/envoy/infra/internal/pulumitest" \
  "$root/packages/envoy/internal/cipher/proxyrules/lean"
printf 'module github.com/sjawhar/envoy\n\ngo 1.27\n' > "$root/packages/envoy/go.mod"
printf 'module github.com/sjawhar/envoy/infra\n\ngo 1.27\n' > "$root/packages/envoy/infra/go.mod"
cat > "$root/packages/envoy/internal/smoke/listener_test.go" <<'GO'
//go:build smoke

package smoke

func TestSmoke(t *testing.T) {}

func TestSmokeASendWhileTheStreamLacksTheAgentSubjectAnswers503(t *testing.T) {}
GO
cat > "$root/packages/envoy/internal/smoke/rdsbundle_test.go" <<'GO'
//go:build smoke && !race

package smoke

func TestRDSBundle(t *testing.T) {}
GO
cat > "$root/packages/envoy/infra/internal/pulumitest/mocks_test.go" <<'GO'
package pulumitest

func TestMocksRecordsAndAnswersAsTheProviderWould(t *testing.T) {}
func TestMocksWithoutComputed(t *testing.T) {}
func TestPlain(t *testing.T) {}
GO
cat > "$root/packages/envoy/infra/internal/pulumitest/home_test.go" <<'GO'
//go:build linux && (amd64 || arm64)

package pulumitest

func TestNewHomeRefusesATarballOfAnotherVersion(t *testing.T) {}
GO
printf '# The Go tags a unit can name.\nbuild:smoke --@rules_go//go/config:tags=smoke\nbuild:race --@rules_go//go/config:race\n' > "$root/.bazelrc"
printf 'name = "airlock"\ndefaultTargets = ["Airlock", "airlock-model"]\n\n[[lean_lib]]\nname = "Airlock"\n\n[[lean_exe]]\nname = "airlock-model"\nroot = "Main"\n' \
  > "$root/packages/envoy/internal/cipher/proxyrules/lean/lakefile.toml"

# record <name> [<fixture>]: a copy of a run's record (run/, or the fixture named) under
# $work/<name>, as gh wrote it: the fixtures keep the step logs as *.log.txt, since .gitignore
# leaves every *.log out. A case may break the copy.
record() {
  rm -rf "${work:?}/$1"
  cp -r "$data/${2:-run}" "$work/$1"
  local log
  for log in "$work/$1"/*.log.txt; do
    mv "$log" "${log%.txt}"
  done
  echo "$work/$1"
}

echo "case: the run's record of every shape parses to the tests it holds"
run=$(record run)
status=0
list=$(python3 "$tool" --from-run "$run" --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "(a) a step that ran is a test of its job by its name" \
  "$(has "$list" "step${tab}Test the search-measure helpers${tab}test${tab}test / test")"
check "(a) a step of a job of a called workflow is its caller's job" \
  "$(has "$list" "step${tab}Build the Lean model${tab}airlock-lean${tab}airlock-lean / airlock-lean")"
check "(a) the runner's own steps are left out" "$(lacks "$list" "^step${tab}\(Set up job\|Complete job\|Post \|Run actions/\)")"
check "(a) a skipped step is left out" "$(lacks "$list" "^step${tab}Test the harness pool${tab}")"
check "(a) a skipped job has no step" "$(lacks "$list" "${tab}browser-image${tab}")"
check "(b) a package is its directory, with the tags its test files' constraints name and the run's race flag" \
  "$(has "$list" "go${tab}packages/envoy/internal/smoke tags=smoke race=off${tab}envoy-smoke${tab}envoy-smoke / envoy-smoke: go-test-events-143029921060/container-smoke.jsonl")"
check "(b) a race-unit file is a race run, read through its module of the longest path; a name the toolchain sets (linux, amd64) is no tag" \
  "$(has "$list" "go${tab}packages/envoy/infra/internal/pulumitest tags=- race=on${tab}envoy-infra-build${tab}envoy-infra-build / envoy-infra-build: go-test-events-143029919659/race-unit-1JKRst.jsonl")"
check "(b) a package with no test files ran nothing" "$(lacks "$list" "natschart")"
check "(b) two Go lines in all" "$(is "$(count "$list" "^go${tab}")" 2)"
check "(c) a report's testsuite file is a Bun test file" \
  "$(has "$list" "bun${tab}scripts/third-party-notices.test.ts${tab}test${tab}bun test scripts/third-party-notices.test.ts")"
check "(c) each file of a report is listed once (seven of scripts/dispatch)" \
  "$(is "$(count "$list" "^bun${tab}scripts/dispatch/__tests__/[^${tab}]*${tab}test${tab}bun test scripts/dispatch$")" 7)"
check "(c) a report's directory is where bun ran, which its files are read from" \
  "$(has "$list" "bun${tab}packages/envoy-client/test/session-stall.ts${tab}envoy-session-stall${tab}bun test ./test/session-stall.ts")"
check "(d) each pool entry is a harness of its job" \
  "$(has "$list" "harness${tab}.github/scripts/check-playwright-version.test.sh${tab}test${tab}test / test: pool entry 000")"
check "(d) three harnesses in all" "$(is "$(count "$list" "^harness${tab}")" 3)"
check "(e) every unittest test is a python test, 164 as the step's Ran line says" \
  "$(is "$(count "$list" "^python${tab}[^${tab}]*${tab}test${tab}test / test: python3 -m unittest$")" 164)"
check "(e) a skipped test ran" \
  "$(has "$list" "python${tab}stream_test.CopyIntoPostgresTest.test_each_awkward_value_reads_back_exact${tab}test${tab}test / test: python3 -m unittest")"
check "(e) a test whose outcome follows its own output ran" \
  "$(has "$list" "python${tab}measure_test.MeasureTest.test_pace_spaces_retry_and_next_search${tab}test${tab}test / test: python3 -m unittest")"
check "(e) the Lake build's executable is its target" \
  "$(has "$list" "lake${tab}airlock-model${tab}airlock-lean${tab}airlock-lean / airlock-lean: lake build")"
check "(e) so is the library whose root module, its name in the lakefile, the build built" \
  "$(has "$list" "lake${tab}Airlock${tab}airlock-lean${tab}airlock-lean / airlock-lean: lake build")"
check "(e) a module that is no library's root is no target" "$(lacks "$list" "^lake${tab}\(Main\|Airlock\.\)")"
check "(e) two Lake targets in all" "$(is "$(count "$list" "^lake${tab}")" 2)"

echo "case: a tag no configuration of .bazelrc sets is kept in the key"
printf 'build:race --@rules_go//go/config:race\n' > "$work/bazelrc-no-smoke"
cp -r "$root" "$work/root-no-smoke"
cp "$work/bazelrc-no-smoke" "$work/root-no-smoke/.bazelrc"
list=$(python3 "$tool" --from-run "$run" --root "$work/root-no-smoke" 2> /dev/null) || true
check "the smoke package's key has its tag" \
  "$(has "$list" "go${tab}packages/envoy/internal/smoke tags=smoke race=off${tab}envoy-smoke${tab}envoy-smoke / envoy-smoke: go-test-events-143029921060/container-smoke.jsonl")"

echo "case: a package no module of the checkout holds stays its import path"
list=$(python3 "$tool" --from-run "$run" --root "$work/root-run/packages/envoy/internal" 2> /dev/null) || true
check "the import path is the test" \
  "$(has "$list" "go${tab}github.com/sjawhar/envoy/internal/smoke tags=- race=off${tab}envoy-smoke${tab}envoy-smoke / envoy-smoke: go-test-events-143029921060/container-smoke.jsonl")"

echo "case: a unittest log whose outcomes do not add up to its Ran line is unreadable"
run=$(record run-outcome)
awk -F'\t' 'done || $3 !~ /Z ok$/ { print; next } { done = 1 }' "$data/run/unittest-step.log.txt" > "$run/unittest-step.log"
status=0
list=$(python3 "$tool" --from-run "$run" --root "$root" 2> "$work/err") || status=$?
check "exits 1" "$(is "$status" 1)"
check "names the log and both counts" \
  "$(contains "$(cat "$work/err")" "unreadable record: unittest-step.log: unittest ran 164 tests, the log names 164 and 163 outcomes")"
check "still writes the list" "$(is "$(count "$list" "^python${tab}")" 164)"

echo "case: a unittest step with no Ran line is unreadable"
run=$(record run-no-ran)
grep -v 'Ran 164 tests' "$data/run/unittest-step.log.txt" > "$run/unittest-step.log"
status=0
python3 "$tool" --from-run "$run" --root "$root" > /dev/null 2> "$work/err" || status=$?
check "exits 1" "$(is "$status" 1)"
check "names the log" "$(contains "$(cat "$work/err")" "unittest-step.log: a python3 -m unittest step with no \`Ran <n> tests\` line")"

echo "case: a pool whose judged count differs from its entries is unreadable"
run=$(record run-judged)
echo 4 > "$run/harness-times-143029917883/judged"
status=0
python3 "$tool" --from-run "$run" --root "$root" > /dev/null 2> "$work/err" || status=$?
check "exits 1" "$(is "$status" 1)"
check "names the pool" "$(contains "$(cat "$work/err")" "harness-times-143029917883: judged says 4, and 3 entries hold a name")"

echo "case: a Bun report that counted errors, or never ended, is unreadable"
run=$(record run-bun)
echo '{"status": 1, "errors": 1}' > "$run/bun-test-reports-143029917883/scripts-dispatch.xml.exit"
rm "$run/bun-test-reports-143029917883/scripts-third-party-notices.xml.exit"
status=0
python3 "$tool" --from-run "$run" --root "$root" > /dev/null 2> "$work/err" || status=$?
check "exits 1" "$(is "$status" 1)"
check "names the report that counted errors" \
  "$(contains "$(cat "$work/err")" "bun-test-reports-143029917883/scripts-dispatch.xml: bun counted 1 errors (bun test scripts/dispatch)")"
check "names the report with no .exit" \
  "$(contains "$(cat "$work/err")" "bun-test-reports-143029917883/scripts-third-party-notices.xml: no .exit beside its .run")"

echo "case: an artifact of a job the run does not have is unreadable"
run=$(record run-job)
mv "$run/harness-times-143029917883" "$run/harness-times-1"
status=0
python3 "$tool" --from-run "$run" --root "$root" > /dev/null 2> "$work/err" || status=$?
check "exits 1" "$(is "$status" 1)"
check "names the artifact" "$(contains "$(cat "$work/err")" "harness-times-1: jobs-steps.json has no job 1")"

# The checkout the scheduled run is read against: the daemon's step-models test behind //go:build
# e2e, which .bazelrc configures, and cmd/listener's forced-order test behind //go:build odatrace,
# which no configuration sets (forced-order.sh passes it itself).
root="$work/root-daily"
mkdir -p "$root/packages/daemon/internal/daemon" "$root/packages/envoy/cmd/listener"
printf 'module github.com/sjawhar/legion/daemon\n\ngo 1.27\n' > "$root/packages/daemon/go.mod"
printf 'module github.com/sjawhar/envoy\n\ngo 1.27\n' > "$root/packages/envoy/go.mod"
cat > "$root/packages/daemon/internal/daemon/step_models_live_test.go" <<'GO'
//go:build e2e

package daemon

func TestStepModelsLive(t *testing.T) {}
GO
cat > "$root/packages/envoy/cmd/listener/forced_order_dedupe_window_test.go" <<'GO'
//go:build odatrace

package main

func TestForcedOrderARepeatIsStoredThoughThePurgeRanAtTheCut(t *testing.T) {}
GO
printf 'build:e2e --@rules_go//go/config:tags=e2e\nbuild:race --@rules_go//go/config:race\n' > "$root/.bazelrc"

echo "case: the steps of a job's log hold the tests no artifact names, and a Go run keeps its tags"
run=$(record daily daily)
status=0
list=$(python3 "$tool" --from-run "$run" --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "a go test without -json, which writes no events file, is each package its log names, under the command's tags and race" \
  "$(has "$list" "go${tab}packages/daemon/internal/daemon tags=e2e race=off${tab}step-models-chain${tab}step-models-chain / step-models-chain: its log of \`go test -tags e2e -count=1 -timeout 40m -v -run '^(TestStepModelsLive|TestTheStandInGivesEachResponseItsOwnID)\$' ./internal/daemon/\`")"
check "a forced-order run keeps odatrace, which no configuration sets, in its key" \
  "$(has "$list" "go${tab}packages/envoy/cmd/listener tags=odatrace race=on${tab}envoy-go-race${tab}envoy-go-race / envoy-go-race (leg 6): go-test-events-144511173294/forced-order-XzdmfR.jsonl")"
check "so it is filed under no plain run of its package" "$(lacks "$list" "^go${tab}packages/envoy/cmd/listener tags=- ")"
check "a Bun file the log names, which holds no test case and so no report names, is a file from the report's directory" \
  "$(has "$list" "bun${tab}packages/envoy-client/src/__tests__/transport-input-types.test.ts${tab}envoy-client${tab}envoy-client / envoy-client: its log, a file bun's report test, long leaves out")"
check "a file a report names keeps the report's line" \
  "$(has "$list" "bun${tab}packages/envoy-client/test/relay-socket-stand-in.test.ts${tab}envoy-client${tab}bun run test:main")"
check "four Bun files in all: the reports' three and the log's one" "$(is "$(count "$list" "^bun${tab}")" 4)"
check "a harness a step runs by its path is a harness from the step's working directory" \
  "$(has "$list" "harness${tab}scripts/e2e-local.test.sh${tab}envoy-e2e-local${tab}envoy-e2e-local / envoy-e2e-local: its step's \`bash scripts/e2e-local.test.sh\`")"
check "so is one a command substitution runs" \
  "$(has "$list" "harness${tab}infra/scripts/operator-token-minters.test.sh${tab}envoy-go-checks${tab}envoy-go-checks / envoy-go-checks: its step's \`parts=\$(bash infra/scripts/operator-token-minters.test.sh --parts)\`")"
check "a harness a pool's arguments name is the pool's record, not the step's" "$(lacks "$list" "^harness${tab}[^${tab}]*dev-broker")"
check "a harness's name inside a string is no harness" "$(lacks "$list" "^harness${tab}daemon-release-gate")"
check "three harnesses in all" "$(is "$(count "$list" "^harness${tab}")" 3)"

echo "case: a forced-order run's key holds odatrace whichever test files ran"
cp -r "$root" "$work/root-daily-untagged"
printf 'package main\n\nfunc TestForcedOrderARepeatIsStoredThoughThePurgeRanAtTheCut(t *testing.T) {}\n' \
  > "$work/root-daily-untagged/packages/envoy/cmd/listener/forced_order_dedupe_window_test.go"
list=$(python3 "$tool" --from-run "$run" --root "$work/root-daily-untagged" 2> /dev/null) || true
check "an untagged test of the run is under odatrace" \
  "$(has "$list" "go${tab}packages/envoy/cmd/listener tags=odatrace race=on${tab}envoy-go-race${tab}envoy-go-race / envoy-go-race (leg 6): go-test-events-144511173294/forced-order-XzdmfR.jsonl")"

echo "case: a step whose go test commands differ in flags is unreadable"
run=$(record daily-flags daily)
awk 'BEGIN { FS = OFS = "\t" } { print }
  !done && $3 ~ /\[36;1mgo test -tags e2e/ { done = 1; $3 = substr($3, 1, index($3, "go test") - 1) "go test -race ./internal/daemon/^[[0m"; print }' \
  "$data/daily/step-models-chain.log.txt" > "$run/step-models-chain.log"
status=0
list=$(python3 "$tool" --from-run "$run" --root "$root" 2> "$work/err") || status=$?
check "exits 1" "$(is "$status" 1)"
check "names the log and the step" \
  "$(contains "$(cat "$work/err")" "unreadable record: step-models-chain.log: a step of step-models-chain / step-models-chain whose go test commands differ in -tags, -race or -json")"
check "lists none of its packages" "$(lacks "$list" "^go${tab}packages/daemon/")"

echo "case: Bun files a log names, of a report the run lacks, are unreadable"
run=$(record daily-bun daily)
rm "$run/bun-test-reports-144511173324/packages/envoy-client/long.xml"*
status=0
python3 "$tool" --from-run "$run" --root "$root" > /dev/null 2> "$work/err" || status=$?
check "exits 1" "$(is "$status" 1)"
check "names the log, the job and the reports" \
  "$(contains "$(cat "$work/err")" "unreadable record: envoy-client.log: the Bun files of envoy-client / envoy-client's step that runs bun_test_run.py test, long cannot be placed")"

# --------------------------------------------------------------------------------- --from-bep

# The checkout the head's jobs are read from, in ci.yaml's shape: each job's if: reads the event
# alone. targets runs a test file in a step of its own; pr-title runs only on a pull request; the
# three test jobs run their classes' units; ci-ok runs always.
root="$work/root-bep"
mkdir -p "$root/.github/workflows" "$root/scripts"
echo 'test("own", () => {});' > "$root/scripts/own.test.ts"
echo 'test("pr", () => {});' > "$root/scripts/pr-only.test.ts"
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on:
  pull_request:
  merge_group:
  workflow_dispatch:
    inputs:
      job:
        type: string
        default: ''
jobs:
  targets:
    runs-on: ubuntu-24.04
    steps:
      - name: Test the repository's own scripts
        run: bun test scripts/own.test.ts
  pr-title:
    if: ${{ github.event_name == 'pull_request' }}
    runs-on: ubuntu-24.04
    steps:
      - run: bun test scripts/pr-only.test.ts
  test-arm64:
    needs: targets
    if: ${{ github.event_name != 'workflow_dispatch' || inputs.job == 'test-arm64' }}
    runs-on: ubuntu-24.04-arm
    steps:
      - run: echo
  test-x86_64:
    needs: targets
    if: ${{ github.event_name != 'workflow_dispatch' || inputs.job == 'test-x86_64' }}
    runs-on: ubuntu-24.04
    steps:
      - run: echo
  test-browser:
    needs: targets
    if: ${{ github.event_name != 'workflow_dispatch' || inputs.job == 'test-browser' }}
    runs-on: ubuntu-24.04
    steps:
      - run: echo
  ci-ok:
    needs: [targets, pr-title, test-arm64, test-x86_64, test-browser]
    if: ${{ always() }}
    runs-on: ubuntu-24.04
    steps:
      - run: echo
YAML

# The stand-in Bazel: `query --output=streamed_jsonproto --query_file=<file>`, answered from
# $STUB_QUERY; each query's text is logged.
cat > "$work/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[ "${1:-}" = query ] || { echo "stand-in bazel: $* is no query" >&2; exit 2; }
for arg in "$@"; do
  case $arg in
    --query_file=*) cat "${arg#--query_file=}" >> "$STUB_LOG" ;;
  esac
done
[[ " $* " == *" --output=streamed_jsonproto "* ]] || { echo "stand-in bazel: no streamed_jsonproto" >&2; exit 2; }
cat "$STUB_QUERY"
STUB
chmod +x "$work/bazel"

# selected <dir> [<unstarted job>:<leg>]...: the ci-targets/selection.json of run 1, as the
# targets job writes it: each bazel-bep-* directory <dir> holds is a leg of a started job, with a
# target where it holds ordinary/bep.json and none where it does not; each argument adds an empty
# leg of a job that did not start. Unless STARTED is set, which names the started jobs instead.
selected() {
  local dir=$1 legs='{}' name job labels started=${STARTED-}
  shift
  for name in "$dir"/bazel-bep-*; do
    job=${name##*/bazel-bep-} labels='[]'
    [[ -f $name/ordinary/bep.json ]] && labels='["//held:by-the-leg"]'
    legs=$(jq -c --arg job "${job%-*}" --arg leg "${job##*-}" --argjson labels "$labels" \
      '.[$job][$leg] = {labels: $labels}' <<<"$legs")
    [[ -n ${STARTED+set} ]] || started+=" ${job%-*}"
  done
  for name in "$@"; do
    legs=$(jq -c --arg job "${name%:*}" --arg leg "${name#*:}" '.[$job][$leg] = {labels: []}' <<<"$legs")
  done
  mkdir -p "$dir/ci-targets"
  jq -n --argjson legs "$legs" --arg started "$started" \
    '{run_id: 1, run_attempt: 1, complete: true, legs: $legs,
      started: ($started | split(" ") | map(select(. != "")) | unique)}' > "$dir/ci-targets/selection.json"
}

# from_bep <dir> <run> <name>: the listing's exit status, stdout and stderr, in $status, $work/out
# and $work/err.
from_bep() {
  status=0
  BAZEL="$work/bazel" STUB_LOG="$work/stub-$3.log" STUB_QUERY="$data/bep/query.jsonl" \
    python3 "$tool" --from-bep "$1" ${2:+--run "$2"} --root "$root" > "$work/out" 2> "$work/err" || status=$?
}

echo "case: a run's BEP files list the tests of the targets its legs ran, each leg's job's class its unit"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$data/bep/query.jsonl" \
  python3 "$tool" --from-bep "$data/bep" --run 47158748266 --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "a leg run under --config=race lists its package with race on (the canonical command line)" \
  "$(has "$list" "go${tab}packages/envoy/internal/dispatch/api tags=- race=on${tab}test-x86_64/x86_64${tab}//packages/envoy/internal/dispatch/api:api_repository_walk_test (leg 1)")"
check "a plain leg lists its packages with race off" \
  "$(has "$list" "go${tab}packages/daemon/internal/textcheck tags=- race=off${tab}test-arm64/arm64${tab}//packages/daemon/internal/textcheck:textcheck_go_list_test (leg 1)")"
check "each Go target's package once: five" "$(is "$(count "$list" "^go${tab}")" 5)"
check "the job's step files hold no test" "$(lacks "$list" "text-checks_steps")"
check "each test job has a job line with its class's unit" \
  "$(is "$(count "$list" "^job${tab}test-\(arm64\|x86_64\|browser\)${tab}test-[a-z0-9_]*${tab}units \(arm64\|x86_64\|browser\)$")" 3)"
check "a job that runs no unit has one naming its own steps" \
  "$(has "$list" "job${tab}targets${tab}targets${tab}its own steps; it runs in every merge group")"
check "so does ci-ok, whose always() holds in a merge group" \
  "$(has "$list" "job${tab}ci-ok${tab}ci-ok${tab}its own steps; it runs in every merge group")"
check "a test file a step of such a job names is that job's" \
  "$(has "$list" "bun${tab}scripts/own.test.ts${tab}targets${tab}its step \"Test the repository's own scripts\" of .github/workflows/ci.yaml")"
check "a job a merge group does not run has no line, and its steps hold nothing" \
  "$(lacks "$list" "pr-title\|pr-only")"
check "one query, of the seven targets the legs ran" \
  "$(is "$(grep -o '//[^ )]*' "$work/stub.log" | sort -u | wc -l | tr -d ' ')" 7)"
check "and of the inner tests in their data" "$(contains "$(cat "$work/stub.log")" 'labels(data, $ran)')"

echo "case: a leg's fresh run is read beside its ordinary one"
mkdir -p "$work/bep-fresh"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$work/bep-fresh/"
mkdir -p "$work/bep-fresh/bazel-bep-test-arm64-1/fresh"
cp "$data/bep/bazel-bep-test-x86_64-1/ordinary/bep.json" "$work/bep-fresh/bazel-bep-test-arm64-1/fresh/bep.json"
selected "$work/bep-fresh"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub-fresh.log" STUB_QUERY="$data/bep/query.jsonl" \
  python3 "$tool" --from-bep "$work/bep-fresh" --run 1 --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "the fresh run's target is the leg's, under the race flag its command line gave" \
  "$(has "$list" "go${tab}packages/envoy/internal/dispatch/api tags=- race=on${tab}test-arm64/arm64${tab}//packages/envoy/internal/dispatch/api:api_repository_walk_test (leg 1)")"
check "and the ordinary run's targets are still listed" \
  "$(has "$list" "go${tab}packages/daemon/internal/textcheck tags=- race=off${tab}test-arm64/arm64${tab}//packages/daemon/internal/textcheck:textcheck_go_list_test (leg 1)")"

# The graph of the service owners bazel/go/defs.bzl and bazel/sh/defs.bzl write, as bazel query
# --output=streamed_jsonproto prints it: a Go owner's public service_test holds its ci-inner Go test
# in data and runs it through its manual runner, tagged ci-service-inner; a timed owner's public
# timed_service_test holds the inner too, with the deadline and its manual service_test before its
# args; a shell owner's service_test holds the harness runner and passes it the harness.
srule() {
  python3 - "$@" <<'PY'
import json
import sys

label, kind, tags, srcs, data, race, *args = sys.argv[1:]
listed = lambda text: [] if text == "-" else text.split(",")
attributes = [{"name": name, "stringListValue": value} for name, value in
              (("tags", listed(tags)), ("srcs", listed(srcs)), ("data", listed(data)), ("args", args))]
if race != "-":
    attributes.append({"name": "race", "stringValue": race})
print(json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": kind, "attribute": attributes}}))
PY
}
{
  srule //plain:plain_test go_test - //plain:plain_test.go //plain:all_files auto
  srule //db:store_test service_test block-network - \
    //db:fixture,//db:store_test_inner,//db:store_test_run,//bazel/go:service-test-run.sh - '-test.run=^TestKeep$'
  srule //db:store_test_run sh_test manual,ci-service-inner //bazel/go:service-test-run.sh //db:store_test_inner -
  srule //db:store_test_inner go_test ci-inner,manual //db:store_test.go //db:all_files on '-test.run=^TestKeep$'
  srule //db:timed_test timed_service_test block-network,deadline:900 - \
    //db:timed_test_service,//db:timed_test_inner,//db:timed_test_run - 900 '$(rootpath :timed_test_service)'
  srule //db:timed_test_service service_test manual,ci-service-inner - //db:timed_test_inner,//db:timed_test_run -
  srule //db:timed_test_run sh_test manual,ci-service-inner //bazel/go:service-test-run.sh //db:timed_test_inner -
  srule //db:timed_test_inner go_test ci-inner,manual //db:store_test.go //db:all_files auto
  srule //shell:db_test service_test block-network - //shell:db.test.sh,//bazel/sh:harness.sh,//:bazel_pins - \
    shell/db.test.sh
  srule //shell:db_test_inner sh_test manual,ci-service-inner //bazel/sh:harness.sh //shell:db.test.sh -
} > "$work/service-query.jsonl"

echo "case: the graph lists each service owner's tests under its public label"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub-service.log" STUB_QUERY="$work/service-query.jsonl" \
  python3 "$tool" --from-graph --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "keeps a plain Go test" "$(has "$list" "go${tab}plain tags=- race=off${tab}test-arm64/arm64${tab}//plain:plain_test")"
check "lists a Go owner's package, under its inner's race, by the owner's label" \
  "$(has "$list" "go${tab}db tags=- race=on${tab}test-arm64/arm64${tab}//db:store_test")"
check "lists a timed Go owner's package by the owner's label" \
  "$(has "$list" "go${tab}db tags=- race=off${tab}test-arm64/arm64${tab}//db:timed_test")"
check "lists a shell owner's harness by the owner's label" \
  "$(has "$list" "harness${tab}shell/db.test.sh${tab}test-arm64/arm64${tab}//shell:db_test")"
check "lists no runner as a harness" "$(lacks "$list" "service-test-run.sh")"
check "lists a shell owner as no Go test" "$(lacks "$list" "^go${tab}shell ")"
check "leaves no owner's internal test in no unit" "$(lacks "$list" "^target${tab}")"
check "lists no internal test as a holder" "$(lacks "$list" "_\(run\|service\|inner\)$")"

echo "case: the BEP lists each service owner's tests under its public label"
mkdir -p "$work/service-bep/bazel-bep-test-arm64-1/ordinary"
cat > "$work/service-bep/bazel-bep-test-arm64-1/ordinary/bep.json" <<'JSON'
{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"sections":[{"optionList":{"option":[{"combinedForm":"--@@rules_go+//go/config:tags=integration"},{"combinedForm":"--@@rules_go+//go/config:race=true"}]}}]}}
{"id":{"testResult":{"label":"//plain:plain_test"}},"testResult":{}}
{"id":{"testResult":{"label":"//db:store_test"}},"testResult":{"executionInfo":{"cachedRemotely":true}}}
{"id":{"testResult":{"label":"//db:timed_test"}},"testResult":{}}
{"id":{"testResult":{"label":"//shell:db_test"}},"testResult":{}}
JSON
selected "$work/service-bep"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub-service-bep.log" STUB_QUERY="$work/service-query.jsonl" \
  python3 "$tool" --from-bep "$work/service-bep" --run 1 --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "keeps a plain Go test's mode" \
  "$(has "$list" "go${tab}plain tags=integration race=on${tab}test-arm64/arm64${tab}//plain:plain_test (leg 1)")"
check "lists a reused Go owner's package by the owner's label" \
  "$(has "$list" "go${tab}db tags=integration race=on${tab}test-arm64/arm64${tab}//db:store_test (leg 1)")"
# Both owners run package db in one mode on this leg, so the list holds that package once, under
# the least of their labels: a row is (kind, test, where) with its least detail (Listing.add).
check "lists the package two owners run in one mode once, under the least label" \
  "$(is "$(printf '%s\n' "$list" | grep -c "^go${tab}db tags=integration race=on${tab}test-arm64/arm64${tab}")" 1)"
check "lists a shell owner's harness by the owner's label" \
  "$(has "$list" "harness${tab}shell/db.test.sh${tab}test-arm64/arm64${tab}//shell:db_test (leg 1)")"
check "lists a shell owner as no Go test" "$(lacks "$list" "^go${tab}shell ")"

echo "case: the BEP lists a timed Go owner's package under its own label"
# The timed owner alone on its leg, so its row is not another owner's of the same package and mode.
mkdir -p "$work/timed-bep/bazel-bep-test-arm64-1/ordinary"
cat > "$work/timed-bep/bazel-bep-test-arm64-1/ordinary/bep.json" <<'JSON'
{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"sections":[{"optionList":{"option":[{"combinedForm":"--@@rules_go+//go/config:tags=integration"},{"combinedForm":"--@@rules_go+//go/config:race=true"}]}}]}}
{"id":{"testResult":{"label":"//db:timed_test"}},"testResult":{}}
JSON
selected "$work/timed-bep"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub-timed-bep.log" STUB_QUERY="$work/service-query.jsonl" \
  python3 "$tool" --from-bep "$work/timed-bep" --run 1 --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "lists a timed Go owner's package by the owner's label" \
  "$(has "$list" "go${tab}db tags=integration race=on${tab}test-arm64/arm64${tab}//db:timed_test (leg 1)")"

echo "case: a service owner whose inner test the graph lacks is an error, not a clean list"
grep -v '"name": "//db:store_test_inner"' "$work/service-query.jsonl" > "$work/service-missing.jsonl"
check "the control: the fixture lost exactly the inner" \
  "$(is "$(($(wc -l < "$work/service-query.jsonl") - $(wc -l < "$work/service-missing.jsonl")))" 1)"
status=0
BAZEL="$work/bazel" STUB_LOG="$work/stub-service-missing.log" STUB_QUERY="$work/service-missing.jsonl" \
  python3 "$tool" --from-bep "$work/service-bep" --run 1 --root "$root" > /dev/null 2> "$work/err" || status=$?
check "exits 2" "$(is "$status" 2)"
check "names the owner" \
  "$(contains "$(cat "$work/err")" "//db:store_test: its service_test holds 0 inner tests the graph has and 0 harness runners in its data")"

echo "case: a BEP directory that names no job of the head is refused"
mkdir -p "$work/bep-odd"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$work/bep-odd/bazel-bep-text-checks-1"
selected "$work/bep-odd"
status=0
BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$data/bep/query.jsonl" \
  python3 "$tool" --from-bep "$work/bep-odd" --run 1 --root "$root" > /dev/null 2> "$work/err" || status=$?
check "exits 2" "$(is "$status" 2)"
check "names the directory" \
  "$(contains "$(cat "$work/err")" "bazel-bep-text-checks-1: no job of the head is bazel-bep-<job>-<leg> of it")"

# The manifest's contract (each route's started jobs, what a leg owes, a manifest from before
# `started`, each refusal) is tested once, in .github/scripts/leg_selection.test.sh; these cases
# hold that --from-bep reads its directory through it and refuses what it refuses.
echo "case: a BEP directory short of a leg its run started is partial, and refused as UNKNOWN"
mkdir -p "$work/bep-partial"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$data/bep/ci-targets" "$work/bep-partial/"
from_bep "$work/bep-partial" 47158748266 partial
check "exits 2 and lists nothing" "$(is "$status:$(wc -c < "$work/out")" 2:0)"
check "names the started leg it lacks as partial" \
  "$(contains "$(cat "$work/err")" "UNKNOWN: the run's selection says its route started bazel-bep-test-x86_64-1, and $work/bep-partial holds no such artifact: the list would be partial")"
check "and owes nothing of test-browser, which the run did not start" "$(is "$(contains "$(cat "$work/err")" 'test-browser')" false)"

echo "case: a named or release run starts one job, and the other jobs' empty legs owe nothing"
mkdir -p "$work/bep-named"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$work/bep-named/"
selected "$work/bep-named" test-x86_64:1 test-browser:1
from_bep "$work/bep-named" 1 named
check "lists the started job's tests, exits 0 and says nothing on stderr" \
  "$(is "$status:$(contains "$(cat "$work/out")" 'test-arm64/arm64'):$(cat "$work/err")" 0:true:)"

echo "case: a started leg is owed its invocation, or, where it ran no test, its empty-part record"
mkdir -p "$work/bep-owed"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$data/bep/bazel-bep-test-x86_64-1" "$work/bep-owed/"
selected "$work/bep-owed"
rm "$work/bep-owed/bazel-bep-test-x86_64-1/ordinary/bep.json"
printf '%064d\n' 0 > "$work/bep-owed/bazel-bep-test-x86_64-1/empty-part"
from_bep "$work/bep-owed" 1 owed
check "a leg with targets that kept only an empty-part record exits 2, named" \
  "$(is "$status:$(contains "$(cat "$work/err")" 'UNKNOWN: bazel-bep-test-x86_64-1 ran 1 target(s) and holds no ordinary/bep.json')" 2:true)"
mkdir -p "$work/bep-empty"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$work/bep-empty/"
mkdir -p "$work/bep-empty/bazel-bep-test-x86_64-1"
selected "$work/bep-empty"
from_bep "$work/bep-empty" 1 empty-unrecorded
check "a leg of no test with no empty-part record exits 2, named" \
  "$(is "$status:$(contains "$(cat "$work/err")" 'UNKNOWN: bazel-bep-test-x86_64-1 ran no test and holds no empty-part record')" 2:true)"
printf '%064d\n' 0 > "$work/bep-empty/bazel-bep-test-x86_64-1/empty-part"
from_bep "$work/bep-empty" 1 empty-recorded
check "with that leg's empty-part record, the list is complete and exits 0" "$(is "$status" 0)"

echo "case: an artifact of a leg the run did not start, another run's manifest, and no --run are refused"
mkdir -p "$work/bep-foreign"
cp -r "$data/bep/bazel-bep-test-arm64-1" "$data/bep/bazel-bep-test-x86_64-1" "$work/bep-foreign/"
STARTED=test-arm64 selected "$work/bep-foreign" test-x86_64:1
from_bep "$work/bep-foreign" 1 foreign
check "an artifact of a job the run did not start exits 2, named" \
  "$(is "$status:$(contains "$(cat "$work/err")" 'UNKNOWN: bazel-bep-test-x86_64-1 is no leg the run.s selection says its route started')" 2:true)"
from_bep "$data/bep" 2 other-run
check "a manifest of another run exits 2, named" "$(is "$status:$(contains "$(cat "$work/err")" 'names run 47158748266, not run 2')" 2:true)"
from_bep "$data/bep" "" no-run
check "--from-bep without --run exits 2" "$(is "$status:$(contains "$(cat "$work/err")" '--from-bep takes --run')" 2:true)"

# --------------------------------------------------------------------- --from-graph, the wrappers

# A head whose test targets are wrapped as bazel/go/defs.bzl, bazel/sh/defs.bzl and
# packages/envoy/scripts/defs.bzl write them, each public test an sh_test: race_test, a Go test
# given a deadline (deadline.sh runs its inner, a race build); smoke_test, a tagged Go wrapper
# given a deadline (deadline.sh runs wrapper.sh, which runs its inner, built with the smoke tag);
# scenario_test, a two-build scenario (deadline.sh runs dispatch-build-test.sh, which runs one
# test of its inner, built with the twobuild tag); checked_test, a checked Go wrapper with no
# deadline (wrapper.sh is its src and runs its inner, a plain build); walk_test, a harness given a
# deadline; and, unwrapped, plain_test, a go_test, and e2e_test, a step_test tagged browser and
# x86_64; tools_test, a with_tools_test with no deadline (with-tools.sh runs its inner, a plain
# build with the pulumilive tag), and tools_deadline_test, one given a deadline (deadline.sh runs with-tools.sh, which runs
# its inner, a race build), each naming its inner in its env's LEGION_WRAPPED_TEST. Each inner is
# tagged ci-inner and manual.
root="$work/root-wrap"
mkdir -p "$root/.github/workflows" "$root/pkg"
touch "$root/pkg/walk.test.sh" "$root/pkg/e2e.test.sh"
cp "$work/root-bep/.github/workflows/ci.yaml" "$root/.github/workflows/ci.yaml"
# rule <label> <rule class> <tags> <srcs> <data> <race> <gotags> [<arg>...]: one rule as bazel
# query --output=streamed_jsonproto prints it; each list is comma-separated, - for none (and, for
# race, an attribute the rule does not have). RULE_ENV, where set, is its env's one entry, KEY=VALUE.
rule() {
  python3 - "$@" <<'PY'
import json
import os
import sys

label, kind, tags, srcs, data, race, gotags, *args = sys.argv[1:]
listed = lambda text: [] if text == "-" else text.split(",")
attributes = [{"name": name, "stringListValue": value} for name, value in
              (("tags", listed(tags)), ("srcs", listed(srcs)), ("data", listed(data)), ("gotags", listed(gotags)),
               ("args", args))]
if race != "-":
    attributes.append({"name": "race", "stringValue": race})
if os.environ.get("RULE_ENV"):
    key, _, value = os.environ["RULE_ENV"].partition("=")
    attributes.append({"name": "env", "stringDictValue": [{"key": key, "value": value}]})
print(json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": kind, "attribute": attributes}}))
PY
}
{
  rule //pkg:plain_test go_test - //pkg:plain_test.go //pkg:all_files auto -
  rule //pkg:race_test sh_test x86_64,deadline:900 //bazel/sh:deadline.sh //pkg:race_test_inner,//:bazel_pins - - \
    900 '$(rootpath :race_test_inner)'
  rule //pkg:race_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files on -
  rule //pkg:smoke_test sh_test deadline:300 //bazel/sh:deadline.sh \
    //bazel/go:wrapper.sh,//pkg:smoke_test_inner,//tools/bazelci/cmd/tagged-tests:tagged-tests - - \
    300 '$(rootpath //bazel/go:wrapper.sh)' --tagged '$(rootpath //tools/bazelci/cmd/tagged-tests)' smoke pkg \
    '$(rootpath :smoke_test_inner)'
  rule //pkg:smoke_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files auto smoke
  rule //pkg:scenario_test sh_test x86_64,deadline:1800 //bazel/sh:deadline.sh \
    //packages/envoy/scripts:dispatch-build-test.sh,//bazel/go:wrapper.sh,//pkg:scenario_inner - - \
    1800 '$(rootpath //packages/envoy/scripts:dispatch-build-test.sh)' --build DISPATCH_PREVIOUS_BUILD=previous \
    --wrapper '$(rootpath //bazel/go:wrapper.sh)' --check '$(rootpath //packages/envoy/scripts:require-one-go-test-pass.sh)' \
    --test TestOne '$(rootpath :scenario_inner)' -test.v=test2json
  rule //pkg:scenario_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files auto twobuild
  rule //pkg:checked_test sh_test x86_64 //bazel/go:wrapper.sh //pkg:checked_test_inner,//pkg:check.sh - - \
    --check '$(rootpath :check.sh)' '$(rootpath :checked_test_inner)'
  rule //pkg:checked_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files off -
  rule //pkg:walk_test sh_test deadline:600 //bazel/sh:deadline.sh //bazel/sh:harness.sh,//pkg:walk.test.sh - - \
    600 '$(rootpath //bazel/sh:harness.sh)' pkg/walk.test.sh
  rule //pkg:e2e_test sh_test browser,x86_64,no-sandbox //bazel/sh:checkout.sh //pkg:e2e.test.sh - - \
    --in pkg -- bash e2e.test.sh
  RULE_ENV='LEGION_WRAPPED_TEST=$(rlocationpath :tools_test_inner)' \
    rule //pkg:tools_test sh_test - //bazel/tools:with-tools.sh //pkg:tools_test_inner,//bazel/tools:go - - \
    -test.run '^(TestOne)$$'
  rule //pkg:tools_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files off pulumilive
  RULE_ENV='LEGION_WRAPPED_TEST=$(rlocationpath :tools_deadline_test_inner)' \
    rule //pkg:tools_deadline_test sh_test deadline:900 //bazel/sh:deadline.sh \
    //bazel/tools:with-tools.sh,//pkg:tools_deadline_test_inner,//bazel/tools:go - - \
    900 '$(rootpath //bazel/tools:with-tools.sh)'
  rule //pkg:tools_deadline_test_inner go_test ci-inner,manual //pkg:plain_test.go //pkg:all_files on -
} > "$work/wrap.jsonl"

echo "case: the head's graph puts each test in its class's unit and holds what each wrapper runs"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub-wrap.log" STUB_QUERY="$work/wrap.jsonl" \
  python3 "$tool" --from-graph --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "one query, of every test" "$(is "$(cat "$work/stub-wrap.log")" 'tests("//...") except labels(binaries, kind("^rig_binaries rule$", //...))')"
check "a go_test with no class tag is arm64's, its package under no tag and no race" \
  "$(has "$list" "go${tab}pkg tags=- race=off${tab}test-arm64/arm64${tab}//pkg:plain_test")"
check "a Go test given a deadline is its inner, a race build, under its own label and class" \
  "$(has "$list" "go${tab}pkg tags=- race=on${tab}test-x86_64/x86_64${tab}//pkg:race_test")"
check "a tagged Go wrapper given a deadline is its inner, under the inner's tag" \
  "$(has "$list" "go${tab}pkg tags=smoke race=off${tab}test-arm64/arm64${tab}//pkg:smoke_test")"
check "a two-build scenario is its inner, under the inner's tag" \
  "$(has "$list" "go${tab}pkg tags=twobuild race=off${tab}test-x86_64/x86_64${tab}//pkg:scenario_test")"
check "a checked Go wrapper with no deadline is its inner" \
  "$(has "$list" "go${tab}pkg tags=- race=off${tab}test-x86_64/x86_64${tab}//pkg:checked_test")"
check "a harness given a deadline holds its harness" \
  "$(has "$list" "harness${tab}pkg/walk.test.sh${tab}test-arm64/arm64${tab}//pkg:walk_test")"
check "a test tagged browser and x86_64 is browser's" \
  "$(has "$list" "harness${tab}pkg/e2e.test.sh${tab}test-browser/browser${tab}//pkg:e2e_test")"
check "a with_tools_test is the inner its env names, under its own label" \
  "$(has "$list" "go${tab}pkg tags=pulumilive race=off${tab}test-arm64/arm64${tab}//pkg:tools_test")"
check "a with_tools_test given a deadline is the inner its env names, a race build" \
  "$(has "$list" "go${tab}pkg tags=- race=on${tab}test-arm64/arm64${tab}//pkg:tools_deadline_test")"
check "no runner is held as a harness" "$(lacks "$list" "deadline.sh\|wrapper.sh\|dispatch-build-test.sh\|with-tools.sh")"
check "no inner test is a target of its own, and every test is in a unit" \
  "$(lacks "$list" "_inner\|^target${tab}\|${tab}no-unit${tab}")"
check "nine tests in all" "$(is "$(count "$list" "^\(go\|harness\)${tab}")" 9)"

echo "case: a leg's BEP names a Go wrapper's public test, and its inner's package is listed under it"
# The BEP names the public test alone, an sh_test: Bazel posts no event of an inner, which no
# pattern names and which is manual.
mkdir -p "$work/bep-wrap/bazel-bep-test-x86_64-1/ordinary"
for label in //pkg:race_test //pkg:checked_test; do
  printf '{"id":{"testResult":{"label":"%s","run":1,"shard":1,"attempt":1}},"testResult":{"status":"PASSED"}}\n' "$label"
done > "$work/bep-wrap/bazel-bep-test-x86_64-1/ordinary/bep.json"
selected "$work/bep-wrap"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub-wrap-bep.log" STUB_QUERY="$work/wrap.jsonl" \
  python3 "$tool" --from-bep "$work/bep-wrap" --run 1 --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "one query, of the public tests the leg ran and the inner tests in their data" \
  "$(is "$(grep -c 'set(//pkg:checked_test //pkg:race_test) in $ran + attr(tags, "\\bci-inner\\b", labels(data, $ran))' "$work/stub-wrap-bep.log")" 1)"
check "a Go test given a deadline is its inner, a race build, under the public label" \
  "$(has "$list" "go${tab}pkg tags=- race=on${tab}test-x86_64/x86_64${tab}//pkg:race_test (leg 1)")"
check "a checked Go wrapper is its inner, a plain build" \
  "$(has "$list" "go${tab}pkg tags=- race=off${tab}test-x86_64/x86_64${tab}//pkg:checked_test (leg 1)")"
check "no inner test is listed of its own" "$(lacks "$list" "_inner")"

# --------------------------------------------------------------------------------- --compare

# The head the comparison reads: a Go package of each kind of holder, test files held, one not
# held, a pool harness under a module's directory, a python module and a lakefile.
root="$work/root-compare"
mkdir -p "$root/packages/p" "$root/packages/q" "$root/scripts" "$root/packages/x/loadtest" "$root/tools" "$root/lean"
printf 'package p\n\nfunc TestP(t *testing.T) {}\n' > "$root/packages/p/p_test.go"
printf 'package q\n\nfunc TestQ(t *testing.T) {}\n' > "$root/packages/q/q_test.go"
touch "$root/scripts/held.test.ts" "$root/scripts/lost.test.ts" "$root/scripts/idle.test.ts" "$root/packages/x/loadtest/cluster.test.sh"
printf 'import unittest\n\n\nclass C(unittest.TestCase):\n    def test_kept(self):\n        pass\n' > "$root/tools/m_test.py"
printf '[[lean_exe]]\nname = "model"\nroot = "Main"\n' > "$root/lean/lakefile.toml"

cat > "$work/head.list" <<LIST
job${tab}lint${tab}lint${tab}its own steps; it runs in every merge group
go${tab}packages/p tags=- race=off${tab}gojob/legs${tab}//packages/p:p_test
go-run${tab}packages/q${tab}gojob/forced${tab}//scripts:forced_test
bun${tab}scripts/held.test.ts${tab}test/test${tab}//scripts:bun_test
bun${tab}scripts/idle.test.ts${tab}no-unit${tab}//scripts:idle_test
target${tab}//scripts:idle_test${tab}no-unit${tab}a test target in no job's unit
harness${tab}packages/x/loadtest/cluster.test.sh${tab}checks/checks${tab}//packages/x:cluster_test
python${tab}m_test${tab}test/test${tab}//tools:unittest_test
lake${tab}model${tab}lean/model${tab}//lean:model
LIST
cat > "$work/run.list" <<LIST
step${tab}Check things${tab}lint${tab}lint / lint
go${tab}packages/p tags=- race=off${tab}gojob${tab}gojob / gojob (leg 1): events.jsonl
go${tab}packages/q tags=- race=on${tab}gojob${tab}gojob / gojob (leg 2): forced-order-abc123.jsonl
bun${tab}scripts/held.test.ts${tab}test${tab}bun test scripts
harness${tab}loadtest/cluster.test.sh${tab}checks${tab}checks / checks: pool entry 000
python${tab}m_test.C.test_kept${tab}test${tab}test / test: python3 -m unittest
lake${tab}model${tab}lean${tab}lean / lean: lake build
LIST

echo "case: --compare passes when every test of the run is held"
status=0
out=$(python3 "$tool" --compare "$work/run.list" "$work/head.list" --root "$root") || status=$?
check "exits 0" "$(is "$status" 0)"
check "a step is held by its job" "$(has "$out" "held${tab}step${tab}Check things${tab}lint${tab}job lint (its own steps; it runs in every merge group)")"
check "a Go package by a go_test of a unit under the same tags and race" \
  "$(has "$out" "held${tab}go${tab}packages/p tags=- race=off${tab}gojob${tab}gojob/legs //packages/p:p_test")"
check "a Go package no go_test runs so by a harness that tests it with its own flags" \
  "$(has "$out" "held${tab}go${tab}packages/q tags=- race=on${tab}gojob${tab}gojob/forced //scripts:forced_test, a harness that runs go test on it with flags of its own")"
check "a Bun file by its path" "$(has "$out" "held${tab}bun${tab}scripts/held.test.ts${tab}test${tab}test/test //scripts:bun_test")"
check "a pool harness by a head harness whose path ends in it" \
  "$(has "$out" "held${tab}harness${tab}loadtest/cluster.test.sh${tab}checks${tab}checks/checks //packages/x:cluster_test")"
check "a python test by its module" "$(has "$out" "held${tab}python${tab}m_test.C.test_kept${tab}test${tab}test/test //tools:unittest_test")"
check "a Lake target by its name" "$(has "$out" "held${tab}lake${tab}model${tab}lean${tab}lean/model //lean:model")"
check "counts them" \
  "$(has "$out" "coverage-list: 7 tests of the run: 7 held at the head, 0 deleted by the head, 0 held by no target and run by no job that runs in every merge group")"

echo "case: --compare fails naming each test no target of a unit holds"
cp "$work/run.list" "$work/run-missing.list"
cat >> "$work/run-missing.list" <<LIST
bun${tab}scripts/lost.test.ts${tab}test${tab}bun test scripts
bun${tab}scripts/idle.test.ts${tab}test${tab}bun test scripts
go${tab}packages/p tags=- race=on${tab}gojob${tab}gojob / gojob-race: daemon-race.jsonl
step${tab}Do it${tab}gonejob${tab}gonejob
LIST
status=0
out=$(python3 "$tool" --compare "$work/run-missing.list" "$work/head.list" --root "$root") || status=$?
check "exits 1" "$(is "$status" 1)"
check "names a test file no target holds" "$(has "$out" "MISSING${tab}bun${tab}scripts/lost.test.ts${tab}test${tab}no target holds scripts/lost.test.ts")"
check "names one only a target of no unit holds" \
  "$(has "$out" "MISSING${tab}bun${tab}scripts/idle.test.ts${tab}test${tab}held only by //scripts:idle_test, which no job's unit names")"
check "names a package no unit runs under the run's race flag, with how the head runs it" \
  "$(has "$out" "MISSING${tab}go${tab}packages/p tags=- race=on${tab}gojob${tab}no unit runs packages/p so; the head runs it as: packages/p tags=- race=off")"
check "names a step of a job the head does not run" \
  "$(has "$out" "MISSING${tab}step${tab}Do it${tab}gonejob${tab}the head's ci.yaml has no job gonejob that a unit or every merge group runs")"
check "counts them" \
  "$(has "$out" "coverage-list: 11 tests of the run: 7 held at the head, 0 deleted by the head, 4 held by no target and run by no job that runs in every merge group")"

echo "case: --compare lists a test the head deleted with its reason, and passes"
cp "$work/run.list" "$work/run-deleted.list"
cat >> "$work/run-deleted.list" <<LIST
harness${tab}scripts/gone.test.sh${tab}test${tab}test / test: pool entry 001
bun${tab}scripts/gone.test.ts${tab}test${tab}bun test scripts
python${tab}m_test.C.test_gone${tab}test${tab}test / test: python3 -m unittest
python${tab}gone_test.C.test_kept${tab}test${tab}test / test: python3 -m unittest
go${tab}packages/r tags=- race=off${tab}gojob${tab}gojob / gojob (leg 1): events.jsonl
lake${tab}old-model${tab}lean${tab}lean / lean: lake build
LIST
status=0
out=$(python3 "$tool" --compare "$work/run-deleted.list" "$work/head.list" --root "$root") || status=$?
check "exits 0" "$(is "$status" 0)"
check "a harness file the head has not" "$(has "$out" "deleted${tab}harness${tab}scripts/gone.test.sh${tab}test${tab}the head has no file scripts/gone.test.sh")"
check "a Bun file the head has not" "$(has "$out" "deleted${tab}bun${tab}scripts/gone.test.ts${tab}test${tab}the head has no file scripts/gone.test.ts")"
check "a python test its module no longer declares" \
  "$(has "$out" "deleted${tab}python${tab}m_test.C.test_gone${tab}test${tab}no m_test.py of the head declares C.test_gone (tools/m_test.py)")"
check "a python module the head has not" "$(has "$out" "deleted${tab}python${tab}gone_test.C.test_kept${tab}test${tab}the head has no module gone_test.py")"
check "a Go package with no test file at the head" "$(has "$out" "deleted${tab}go${tab}packages/r tags=- race=off${tab}gojob${tab}the head has no Go test file in packages/r")"
check "a Lake target no lakefile declares" "$(has "$out" "deleted${tab}lake${tab}old-model${tab}lean${tab}no lakefile of the head declares old-model")"
check "counts them" \
  "$(has "$out" "coverage-list: 13 tests of the run: 7 held at the head, 6 deleted by the head, 0 held by no target and run by no job that runs in every merge group")"

echo "case: a list line that is not four fields is refused"
printf 'bun\tscripts/held.test.ts\n' > "$work/bad.list"
status=0
python3 "$tool" --compare "$work/bad.list" "$work/head.list" --root "$root" > /dev/null 2> "$work/err" || status=$?
check "exits 2" "$(is "$status" 2)"
check "names the line" "$(contains "$(cat "$work/err")" "bad.list:1: a list line is four tab-separated fields, this one has 2")"

echo "case: each job a merge group runs that runs no unit holds the tests its own steps run"
root="$work/root-native"
cp -R "$script_dir/testdata/coverage-list-native" "$root"
mkdir -p "$root/.github/scripts" "$root/scripts" "$work/native-bin"
cp "$script_dir/../.github/scripts/"{go_legs,go_build_tags}.py "$root/.github/scripts/"
touch "$root/scripts/own.test.sh" "$root/scripts/modelled.test.sh" "$root/scripts/full.test.sh" \
  "$root/scripts/pr-only.test.sh" "$root/scripts/helper.py"
cat > "$work/native-bin/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[ "${1:-}" = query ] || { echo "stand-in bazel: $* is no query" >&2; exit 2; }
query=
format=label
for arg in "$@"; do
  case $arg in
    --query_file=*) query=$(cat "${arg#--query_file=}") ;;
    --output=*) format=${arg#--output=} ;;
  esac
done
case "$query" in
  'tests("//...") except labels(binaries, kind("^rig_binaries rule$", //...))'|'tests("//scripts:modelled_test")')
    case "$format" in
      streamed_jsonproto)
        printf '%s\n' '{"type":"RULE","rule":{"name":"//scripts:modelled_test","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//scripts:modelled.test.sh"]}]}}'
        if [ "$query" = 'tests("//...") except labels(binaries, kind("^rig_binaries rule$", //...))' ]; then
          printf '%s\n' \
            '{"type":"RULE","rule":{"name":"//packages/dispatch:e2e_ask_card","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//bazel/sh:checkout.sh"]},{"name":"args","stringListValue":["--in","packages/dispatch","--","bun","run","e2e:ask-card:run"]}]}}' \
            '{"type":"RULE","rule":{"name":"//scripts:checkout_test","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//bazel/sh:checkout.sh"]},{"name":"args","stringListValue":["--in","scripts","--","bash","-c","'\''./own.test.sh && python3 helper.py'\''"]}]}}'
        fi
        ;;
      label)
        printf '%s\n' '//scripts:modelled_test'
        if [ "$query" = 'tests("//...") except labels(binaries, kind("^rig_binaries rule$", //...))' ]; then
          printf '%s\n' '//packages/dispatch:e2e_ask_card' '//scripts:checkout_test'
        fi
        ;;
      *) echo "stand-in bazel: unsupported output $format" >&2; exit 2 ;;
    esac
    ;;
  tests\(*) ;;
  *) echo "stand-in bazel: unexpected query $query" >&2; exit 2 ;;
esac
STUB
cat > "$work/native-bin/go" <<'STUB'
#!/usr/bin/env bash
if [ "${NATIVE_INVENTORY_FAIL:-}" = go ]; then exit 42; fi
case "$1 $2" in
  "env GOROOT") printf '\n' ;; # No root binary: toolchain_go falls back to this stand-in on PATH.
  "list -e") printf '%s\n' "$PWD/a" "$PWD/b" "$PWD/docs" "$PWD/fresh" ;;
  "test -list") printf '%s\n' TestOne TestTwo TestFresh ;;
  *) echo "unexpected Go inventory: $*" >&2; exit 2 ;;
esac
STUB
cat > "$work/native-bin/bun" <<'STUB'
#!/usr/bin/env bash
if [ "${NATIVE_INVENTORY_FAIL:-}" = bun ]; then exit 43; fi
case "$*" in
  "run browser --list --reporter=json")
    printf '{"config":{"rootDir":"%s/web/e2e"},"suites":[{"specs":[{"file":"ask.e2e.ts","tests":[{"projectName":"chromium"},{"projectName":"iphone"}]}]}]}\n' "$NATIVE_ROOT"
    ;;
  "run e2e:ask-card:run --list --reporter=json")
    [ "$PWD" = "$NATIVE_ROOT/packages/dispatch" ] || exit 2
    printf '{"config":{"rootDir":"%s/packages/dispatch/e2e"},"suites":[{"suites":[{"specs":[' "$NATIVE_ROOT"
    separator=
    for spec in rewrite define menu quote; do
      printf '%s{"file":"ask-card-%s.e2e.ts","tests":[{"projectName":"chromium"}' "$separator" "$spec"
      if [ "${OMIT_ASK_CARD:-}" != "$spec" ]; then printf ',{"projectName":"iphone"}'; fi
      printf ']}'
      separator=,
    done
    printf ']}]}]}\n'
    ;;
  *) echo "unexpected Bun inventory: $*" >&2; exit 2 ;;
esac
STUB
chmod +x "$work/native-bin/bazel" "$work/native-bin/go" "$work/native-bin/bun"
native_list() {
  PATH="$work/native-bin:$PATH" NATIVE_ROOT="$root" BAZEL="$work/native-bin/bazel" \
    python3 "$tool" --from-graph --root "$root" --units "$1"
}
status=0
list=$(native_list "$root/units.json" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "both plain legs' packages are held" "$(is "$(count "$list" "^go${tab}mod/[ab] tags=- race=off${tab}plain${tab}")" 2)"
check "the real lister's last leg includes a package absent from its assignment file" \
  "$(contains "$list" "^go${tab}mod/fresh tags=- race=off${tab}plain${tab}")"
check "the split race pipeline preserves its build mode" \
  "$(contains "$list" "^go${tab}mod/docs tags=- race=on${tab}race${tab}")"
check "a projected matrix inventories both full-manifest legs" \
  "$(is "$(count "$list" "^go${tab}mod/[ab] tags=- race=off${tab}projected${tab}")" 2)"
check "a projected matrix retains the package assigned dynamically to the last full leg" \
  "$(contains "$list" "^go${tab}mod/fresh tags=- race=off${tab}projected${tab}")"
check "a native Bun script expands to its files" "$(contains "$list" "^bun${tab}lib/kept.test.ts${tab}plain${tab}")"
check "its native exclusion remains an exclusion" "$(lacks "$list" "^bun${tab}lib/skip.test.ts${tab}")"
check "native Python modules are held" "$(contains "$list" "^python${tab}kept_test${tab}plain${tab}")"
check "native harnesses are held" "$(contains "$list" "^harness${tab}scripts/own.test.sh${tab}plain${tab}")"
check "a non-Playwright checkout step still holds the shell script its quoted command names" \
  "$(has "$list" "harness${tab}scripts/own.test.sh${tab}no-unit${tab}//scripts:checkout_test")"
check "it still holds another file its quoted command names" \
  "$(has "$list" "harness${tab}scripts/helper.py${tab}no-unit${tab}//scripts:checkout_test")"
check "a job that runs no unit has a job line naming its own steps" \
  "$(has "$list" "job${tab}browser${tab}browser${tab}its own steps; it runs in every merge group")"
check "the job a local call runs is its caller's, and Playwright lists both actual projects" \
  "$(is "$(count "$list" "^browser${tab}web/e2e/ask.e2e.ts project=.*${tab}browser${tab}")" 2)"
check "a called job its inputs leave out holds nothing" "$(lacks "$list" "^harness${tab}scripts/full.test.sh${tab}")"
check "a job a merge group does not run has no line, and its steps hold nothing" "$(lacks "$list" "pr-only")"
check "a job of the units is held by its units" "$(has "$list" "job${tab}graph${tab}graph${tab}units graph")"
check "its target holds its test in the unit" \
  "$(has "$list" "harness${tab}scripts/modelled.test.sh${tab}graph/graph${tab}//scripts:modelled_test")"
check "and its own steps hold nothing" "$(lacks "$list" "^harness${tab}scripts/modelled.test.sh${tab}graph${tab}")"
printf '{}\n' > "$work/no-units.json"
status=0
list=$(native_list "$work/no-units.json" 2> "$work/err") || status=$?
check "with no units the listing still exits 0" "$(is "$status" 0)"
check "a job then holds its test by its own step" \
  "$(has "$list" "harness${tab}scripts/modelled.test.sh${tab}graph${tab}its step \"scripts/modelled.test.sh\" of .github/workflows/ci.yaml")"
check "and the target is in no unit" \
  "$(has "$list" "target${tab}//scripts:modelled_test${tab}no-unit${tab}a test target in no job's unit")"

echo "case: a failed native framework inventory cannot produce coverage"
for framework in go bun; do
  status=0
  NATIVE_INVENTORY_FAIL="$framework" native_list "$root/units.json" > /dev/null 2> "$work/err" || status=$?
  check "failed $framework inventory exits 2" "$(is "$status" 2)"
  check "failed $framework inventory names the native command" "$(contains "$(cat "$work/err")" "native inventory")"
done

echo "case: graph-backed ask-card coverage retains all four specs in both projects"
cp -R "$root" "$work/root-ask-card"
root="$work/root-ask-card"
mkdir -p "$root/packages/dispatch/e2e"
cat > "$root/packages/dispatch/package.json" <<'JSON'
{
  "scripts": {
    "e2e:ask-card:run": "playwright test --config e2e/playwright.config.ts --project=chromium --project=iphone e2e/ask-card-rewrite.e2e.ts e2e/ask-card-define.e2e.ts e2e/ask-card-menu.e2e.ts e2e/ask-card-quote.e2e.ts"
  }
}
JSON
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: Graph-backed browser inventory fixture
on:
  merge_group:
  pull_request:
jobs:
  dispatch-browser-pr:
    if: ${{ github.event_name != 'workflow_dispatch' }}
    steps:
      - name: Browser-test ask cards
        working-directory: packages/dispatch
        run: bun run e2e:ask-card:run
YAML
cat > "$root/units.json" <<'JSON'
{
  "dispatch-browser-pr": {
    "ask-card": { "patterns": ["//packages/dispatch:e2e_ask_card"], "runs": [] }
  }
}
JSON
: > "$work/ask-card-run.list"
for spec in rewrite define menu quote; do
  touch "$root/packages/dispatch/e2e/ask-card-$spec.e2e.ts"
  for project in chromium iphone; do
    printf 'browser\tpackages/dispatch/e2e/ask-card-%s.e2e.ts project=%s\tdispatch-browser-pr\tnative Playwright\n' \
      "$spec" "$project" >> "$work/ask-card-run.list"
  done
done
status=0
list=$(native_list "$root/units.json" 2> "$work/err") || status=$?
check "the graph-backed browser listing exits 0" "$(is "$status" 0)"
check "the graph-backed browser listing says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "the browser job is held by its ask-card unit, not by its own steps" \
  "$(has "$list" "job${tab}dispatch-browser-pr${tab}dispatch-browser-pr${tab}units ask-card")"
for spec in rewrite define menu quote; do
  for project in chromium iphone; do
    check "ask-card $spec in $project is held by the graph-backed unit" \
      "$(has "$list" "browser${tab}packages/dispatch/e2e/ask-card-$spec.e2e.ts project=$project${tab}dispatch-browser-pr/ask-card${tab}//packages/dispatch:e2e_ask_card")"
  done
done
check "all eight browser entries belong to the graph-backed unit" "$(is "$(count "$list" "^browser${tab}")" 8)"
printf '%s\n' "$list" > "$work/ask-card-head.list"
status=0
out=$(python3 "$tool" --compare "$work/ask-card-run.list" "$work/ask-card-head.list" --root "$root") || status=$?
check "the graph retains native ask-card coverage" "$(is "$status" 0)"
check "all eight native browser entries are held" "$(is "$(count "$out" "^held${tab}browser${tab}")" 8)"

echo "case: omitting one graph-backed Playwright project entry fails coverage comparison"
status=0
list=$(OMIT_ASK_CARD=quote native_list "$root/units.json" 2> "$work/err") || status=$?
check "an incomplete but valid framework listing exits 0" "$(is "$status" 0)"
check "the incomplete framework listing says nothing on stderr" "$(is "$(cat "$work/err")" "")"
printf '%s\n' "$list" > "$work/ask-card-omitted.list"
status=0
out=$(python3 "$tool" --compare "$work/ask-card-run.list" "$work/ask-card-omitted.list" --root "$root") || status=$?
check "the omitted browser entry makes comparison exit 1" "$(is "$status" 1)"
check "comparison names the missing ask-card spec and project" \
  "$(contains "$out" "^MISSING${tab}browser${tab}packages/dispatch/e2e/ask-card-quote.e2e.ts project=iphone${tab}dispatch-browser-pr${tab}")"
check "exactly the omitted browser entry is missing" "$(is "$(count "$out" "^MISSING${tab}browser${tab}")" 1)"
check "the other seven native browser entries are still held" "$(is "$(count "$out" "^held${tab}browser${tab}")" 7)"

echo "case: a failed graph-backed Playwright inventory cannot produce coverage"
status=0
NATIVE_INVENTORY_FAIL=bun native_list "$root/units.json" > /dev/null 2> "$work/err" || status=$?
check "failed graph-backed Playwright inventory exits 2" "$(is "$status" 2)"
check "the failure names the ask-card inventory command" \
  "$(contains "$(cat "$work/err")" "native inventory bun run e2e:ask-card:run --list --reporter=json")"

summary "coverage-list.py reads each shape of a run's record, a run's BEP files, and compares the two lists"
