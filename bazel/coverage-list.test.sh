#!/usr/bin/env bash
# Tests for bazel/coverage-list.py, the comparison that says no test is lost: each of the five
# shapes of a run's record parses to the tests it holds, the steps of a job's log list the tests no
# artifact holds (a go test without -json, a Bun file with no test case, a Lake library, a harness
# a step runs by its path), a Go run keeps every tag it ran under, a record it cannot read fails the
# list and names it, the head's graph lists the tests of each target of a pattern set of
# .github/ci/configurations.json under the race flag its configuration's flags give, with a line
# for each job that runs in a merge group, a configurations file the head's list cannot read is
# refused, manual targets require a configuration-wide explicit label, build-only holders prove
# compilation but not execution, and --compare passes when every test is held, fails naming a
# test no target of a unit holds, and lists a test the head deleted with its reason.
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
#         jobs-steps.json   as run/'s, five jobs' objects whole over two pages;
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
#   bep/  query.jsonl, `bazel query --output=streamed_jsonproto` of the seven test targets the two
#         legs of text-checks ran in a pull-request run, 47158748266, at its head, each rule cut to
#         its name, rule class, srcs, data and args.
# The checkouts each case reads (go.mod files, Go and Python test files, .bazelrc, ci.yaml,
# .github/ci/configurations.json) are written here by hand, under $TMPDIR (mktemp -d honours it),
# never /tmp by name. A stand-in Bazel answers the queries --from-graph asks from query.jsonl, so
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

# --------------------------------------------------------------------------------- --from-graph

# The checkout the head's jobs are read from: lint and changes run on every change, held runs on
# every run but a pull request's skip run (ci-ok-classes.jq's same-head class), browser-report starts
# by its own gate (the planned class), which every merge group's whole plan sets, ci-ok is exempt,
# text-checks is selected by its output; lint, held and browser-report each run a test file in a
# step of their own. Its configurations file holds text-checks' two units as two configurations, one
# under --config=race, each unit's patterns cut to the targets query.jsonl holds, so the graph names
# each of them.
root="$work/root-bep"
mkdir -p "$root/.github/workflows" "$root/.github/ci" "$root/scripts"
echo 'test("own", () => {});' > "$root/scripts/own.test.ts"
echo 'test("held", () => {});' > "$root/scripts/held-run.test.ts"
echo 'test("gated", () => {});' > "$root/scripts/gated-run.test.ts"
printf 'build:race --@rules_go//go/config:race\n' > "$root/.bazelrc"
cat > "$root/.github/ci/configurations.json" <<'JSON'
{
  "configurations": [
    {
      "name": "arm64-race-900",
      "architecture": "arm64",
      "job": "shard",
      "command": "test",
      "flags": ["--config=race", "--test_timeout=900"],
      "pattern_sets": [
        {
          "from": "text-checks/repository-walks",
          "patterns": ["//packages/envoy/internal/dispatch/api:api_repository_walk_test"]
        }
      ]
    },
    {
      "name": "arm64-timeout-900",
      "architecture": "arm64",
      "job": "shard",
      "command": "test",
      "flags": ["--test_timeout=900"],
      "pattern_sets": [
        {
          "from": "text-checks/text-checks",
          "patterns": [
            "//packages/daemon/internal/textcheck:textcheck_test",
            "//packages/daemon/internal/textcheck:textcheck_go_list_test",
            "//tools/...",
            "//packages/daemon/internal/supervise:supervise_table_pins_test",
            "//.github/ci/jobs:text-checks_steps"
          ]
        }
      ]
    }
  ]
}
JSON
cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: [merge_group]
env:
  CI_OK_EXEMPT: '["ci-ok"]'
jobs:
  changes:
    runs-on: ubuntu-24.04
    steps:
      - run: echo
  lint:
    needs: changes
    if: ${{ !cancelled() }}
    runs-on: ubuntu-24.04
    steps:
      - name: Test the repository's own scripts
        run: bun test scripts/own.test.ts
  held:
    needs: changes
    if: ${{ !cancelled() && !needs.changes.outputs.same_head_run }}
    runs-on: ubuntu-24.04
    steps:
      - name: Test the held scripts
        run: bun test scripts/held-run.test.ts
  browser-report:
    needs: changes
    if: ${{ !cancelled() && needs.changes.outputs.browser_report_planned == 'true' }}
    runs-on: ubuntu-24.04
    steps:
      - name: Test the gated scripts
        run: bun test scripts/gated-run.test.ts
  text-checks:
    needs: changes
    if: ${{ needs.changes.outputs.text_checks == 'true' }}
    runs-on: ubuntu-24.04
    steps:
      - run: echo
  ci-ok:
    needs: [changes, lint, held, browser-report, text-checks]
    if: ${{ always() }}
    runs-on: ubuntu-24.04
    steps:
      - run: echo
YAML

# The stand-in Bazel: `query --output=streamed_jsonproto --query_file=<file>`, answered from
# query.jsonl; each query's text is logged.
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

echo "case: the head's graph lists each test under its pattern set's unit and its configuration's race flag"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$data/bep/query.jsonl" \
  python3 "$tool" --from-graph --root "$root" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "a set whose configuration passes --config=race lists its package with race on" \
  "$(has "$list" "go${tab}packages/envoy/internal/dispatch/api tags=- race=on${tab}text-checks/repository-walks${tab}//packages/envoy/internal/dispatch/api:api_repository_walk_test")"
check "a set whose configuration passes no race config lists its packages with race off" \
  "$(has "$list" "go${tab}packages/daemon/internal/textcheck tags=- race=off${tab}text-checks/text-checks${tab}//packages/daemon/internal/textcheck:textcheck_go_list_test")"
check "a wildcard of a set holds the targets under it" \
  "$(has "$list" "go${tab}tools/moves/registry tags=- race=off${tab}text-checks/text-checks${tab}//tools/moves/registry:registry_test")"
check "every test target is in a set, so none is listed under no unit" "$(lacks "$list" "${tab}no-unit${tab}")"
check "each Go target's package once: five" "$(is "$(count "$list" "^go${tab}")" 5)"
check "the job's step files hold no test" "$(lacks "$list" "text-checks_steps")"
check "the selected job has a job line with its units" \
  "$(has "$list" "job${tab}text-checks${tab}text-checks${tab}units repository-walks, text-checks")"
check "a job that runs on every change has one" \
  "$(has "$list" "job${tab}lint${tab}lint${tab}always_run, which runs in every merge group")"
check "an exempt job has one" "$(has "$list" "job${tab}ci-ok${tab}ci-ok${tab}CI_OK_EXEMPT, which runs in every merge group")"
check "a job the skip term holds back on a skip run alone has one, as every merge group runs it" \
  "$(has "$list" "job${tab}held${tab}held${tab}same_head, which runs in every merge group")"
check "and a test file a step of it names is that job's" \
  "$(has "$list" "bun${tab}scripts/held-run.test.ts${tab}held${tab}its step \"Test the held scripts\" of .github/workflows/ci.yaml")"
check "a test file a step of a job that runs on every change names is that job's" \
  "$(has "$list" "bun${tab}scripts/own.test.ts${tab}lint${tab}its step \"Test the repository's own scripts\" of .github/workflows/ci.yaml")"
# planned_rows <list>: the planned job's line and its step's test file both listed.
planned_rows() {
  [ "$(has "$1" "job${tab}browser-report${tab}browser-report${tab}planned by browser_report_planned, which every merge group's whole plan sets")" = true ] &&
    [ "$(has "$1" "bun${tab}scripts/gated-run.test.ts${tab}browser-report${tab}its step \"Test the gated scripts\" of .github/workflows/ci.yaml")" = true ] &&
    echo true || echo false
}
planned_held=$(planned_rows "$list")
check "a job its own gate starts has one, as every merge group's whole plan sets the gate, and its step's test file is its" \
  "$planned_held"
# Negative control: a copy of coverage-list.py that reads no planned class, beside the modules it
# imports, which lists neither.
mkdir -p "$work/no-planned/bazel" "$work/no-planned/.github"
for module in "$script_dir"/*.py; do ln -sf "$module" "$work/no-planned/bazel/"; done
rm "$work/no-planned/bazel/coverage-list.py"
ln -sf "$script_dir/../.github/scripts" "$work/no-planned/.github/scripts"
sed 's/classes.get("planned") or {}/{}/' "$tool" > "$work/no-planned/bazel/coverage-list.py"
control_list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$data/bep/query.jsonl" \
  python3 "$work/no-planned/bazel/coverage-list.py" --from-graph --root "$root" 2>/dev/null) || true
check "negative control: a copy that reads no planned class lists neither" \
  "$([ "$planned_held" = true ] && [ "$(planned_rows "$control_list")" = false ] &&
    [ "$(has "$control_list" "job${tab}lint${tab}lint${tab}always_run, which runs in every merge group")" = true ] && echo true || echo false)"

echo "case: target-tag queries match whole Bazel tag-list elements"
status=0
python3 - "$script_dir" <<'PY' || status=$?
import re
import sys

sys.path.insert(0, sys.argv[1])
from bazel_patterns import expression

text = expression(["//packages/daemon/cmd/legion:all"], "release-cross-build")
match = re.fullmatch(r'attr\(tags, "([^"]+)", "//packages/daemon/cmd/legion:all"\)', text)
if not match:
    raise AssertionError(f"expected a tag filter over the requested target, got {text!r}")
pattern = re.compile(match[1])
for tags, want in [
    ("[release-cross-build]", True),
    ("[manual, release-cross-build]", True),
    ("[release-cross-build, manual]", True),
    ("[a, release-cross-build, b]", True),
    ("[]", False),
    ("[manual]", False),
    ("[release-cross-build-extra]", False),
    ("[extra-release-cross-build]", False),
    ("[release-cross-build_extra]", False),
    ("[extra_release-cross-build]", False),
    ("[release-cross-build.v2]", False),
    ("[v2.release-cross-build]", False),
    ("[release-cross-build:1]", False),
    ("[foo/release-cross-build]", False),
]:
    got = bool(pattern.search(tags))
    if got != want:
        raise AssertionError(f"{text!r} matches {tags!r} = {got}; want {want}")
PY
check "the emitted target-tag regex accepts exact tags and rejects near-misses" "$(is "$status" 0)"

echo "case: executed test sets keep coverage beside tagged and untagged build sets"
build_root="$work/root-build-only"
cp -r "$root" "$build_root"
jq '.configurations[1].pattern_sets[0].patterns |=
      map(select(. != "//tools/..." and . != "//packages/daemon/internal/supervise:supervise_table_pins_test")) |
    .configurations += [{
      name: "arm64-release-builds", architecture: "arm64", job: "shard",
      command: "build", flags: ["--test_timeout=900"],
      pattern_sets: [
        {from: "release/builds", target_tag: "release-cross-build", patterns: ["//tools/..."]},
        {from: "release/compile-only", patterns: ["//packages/daemon/internal/supervise:supervise_table_pins_test"]}
      ]
    }]' \
  "$root/.github/ci/configurations.json" > "$build_root/.github/ci/configurations.json"
status=0
build_list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$data/bep/query.jsonl" \
  python3 "$tool" --from-graph --root "$build_root" 2> "$work/err") || status=$?
check "the mixed test/build configurations read successfully" "$(is "$status" 0)"
check "the untagged test set retains execution coverage" \
  "$(has "$build_list" "go${tab}packages/daemon/internal/textcheck tags=- race=off${tab}text-checks/text-checks${tab}//packages/daemon/internal/textcheck:textcheck_go_list_test")"
check "the tagged build set gives its matching test no execution credit" \
  "$(has "$build_list" "target${tab}//tools/moves/registry:registry_test${tab}no-unit${tab}a test target in no job's unit")"
check "the untagged build set also gives its test no execution credit" \
  "$(has "$build_list" "target${tab}//packages/daemon/internal/supervise:supervise_table_pins_test${tab}no-unit${tab}a test target in no job's unit")"

# odd_configurations <name> <from> <patterns JSON>: a copy of the checkout above whose
# configurations file holds one configuration with one pattern set.
odd_configurations() {
  cp -r "$root" "$work/$1"
  printf '{"configurations": [{"name": "odd", "architecture": "arm64", "job": "shard", "command": "test", "flags": [], "pattern_sets": [{"from": "%s", "patterns": %s}]}]}\n' \
    "$2" "$3" > "$work/$1/.github/ci/configurations.json"
  echo "$work/$1"
}

echo "case: a pattern set whose from is no <job>/<unit> is refused"
odd=$(odd_configurations root-odd-from text-checks '["//tools/..."]')
status=0
BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$data/bep/query.jsonl" \
  python3 "$tool" --from-graph --root "$odd" > /dev/null 2> "$work/err" || status=$?
check "exits 2" "$(is "$status" 2)"
check "  naming the configuration and the set" \
  "$(contains "$(cat "$work/err")" "coverage-list: .github/ci/configurations.json: configuration 'odd' pattern set from 'text-checks': its from is no <job>/<unit>")"

echo "case: a pattern set that names no target is refused"
odd=$(odd_configurations root-odd-patterns text-checks/text-checks '["-//tools/..."]')
status=0
BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$data/bep/query.jsonl" \
  python3 "$tool" --from-graph --root "$odd" > /dev/null 2> "$work/err" || status=$?
check "exits 2" "$(is "$status" 2)"
check "  naming the set" \
  "$(contains "$(cat "$work/err")" "configuration 'odd' pattern set from 'text-checks/text-checks': its patterns name no target")"

echo "case: a checkout with no configurations file is refused"
cp -r "$root" "$work/root-no-configurations"
rm "$work/root-no-configurations/.github/ci/configurations.json"
status=0
BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$data/bep/query.jsonl" \
  python3 "$tool" --from-graph --root "$work/root-no-configurations" > /dev/null 2> "$work/err" || status=$?
check "exits 2" "$(is "$status" 2)"
check "  naming the file" "$(contains "$(cat "$work/err")" "coverage-list: .github/ci/configurations.json cannot be read")"

# Both proof readers over the same graph: one manual test, one ordinary test with a different
# tag containing "manual", and an explicitly requested manual compile-only target.
root="$work/root-controls"
mkdir -p "$root/.github/ci" "$root/.github/workflows" "$root/.github/scripts" "$root/bazel"
cp "$script_dir/../.github/scripts/ci-bazel-jobs.test.sh" "$script_dir/../.github/scripts/test-lib.sh" "$root/.github/scripts/"
cp "$script_dir/bazel_patterns.py" "$root/bazel/"
cp "$work/root-bep/.github/workflows/ci.yaml" "$root/.github/workflows/"
for package in manual plain compile; do
  mkdir -p "$root/$package"
  printf 'package %s\n\nfunc TestHeld(t *testing.T) {}\n' "$package" > "$root/$package/held_test.go"
done
cat > "$work/control-query.jsonl" <<'JSON'
{"type":"RULE","rule":{"name":"//manual:manual","ruleClass":"go_test","attribute":[{"name":"tags","stringListValue":["manual"]}]}}
{"type":"RULE","rule":{"name":"//plain:plain_test","ruleClass":"go_test","attribute":[{"name":"tags","stringListValue":["no-sandbox","not-manual"]}]}}
{"type":"RULE","rule":{"name":"//compile:compile_test","ruleClass":"go_test","attribute":[{"name":"tags","stringListValue":["manual"]}]}}
JSON
cat > "$work/control-bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[ "${1:-}" = query ] || { echo "stand-in bazel: $* is no query" >&2; exit 2; }
format=label
text=""
for arg in "$@"; do
  case $arg in
    --output=*) format=${arg#--output=} ;;
    --query_file=*) text=$(cat "${arg#--query_file=}") ;;
  esac
done
printf '%s\n' "$text" >> "$STUB_LOG"
if [ "$format" = streamed_jsonproto ]; then
  cat "$STUB_QUERY"
elif [ "$text" = 'tests("//suite:all_tests")' ]; then
  printf '%s\n' '//manual:manual' '//plain:plain_test'
else
  echo "stand-in bazel: unsupported query $text" >&2
  exit 2
fi
if [ -n "${STUB_FAIL_QUERY:-}" ] && [[ "$text" == *"$STUB_FAIL_QUERY"* ]]; then
  echo "ERROR: unreadable control query" >&2
  exit 1
fi
STUB
chmod +x "$work/control-bazel"
printf 'go\tmanual tags=- race=off\ttext-checks\tpreviously executed\n' > "$work/manual-run.list"
printf 'go\tplain tags=- race=off\ttext-checks\tpreviously executed\n' > "$work/plain-run.list"

# control_configuration <command> <pattern sets JSON>: the compile-only target stays required
# independently of the command used for the tests.
control_configuration() {
  jq -n --arg command "$1" --argjson sets "$2" \
    '{configurations: [
      {name: "compile", command: "build", pattern_sets: [{from: "text-checks/compile", patterns: ["//compile:compile_test"]}]},
      {name: "control", command: $command, pattern_sets: $sets}]}' > "$root/.github/ci/configurations.json"
}
control_graph() {
  status=0
  BAZEL="$work/control-bazel" STUB_LOG="$work/control.log" STUB_QUERY="$work/control-query.jsonl" \
    python3 "$tool" --from-graph --root "$root" > "$work/control-head.list" 2> "$work/err" || status=$?
}
control_compare() {
  status=0
  out=$(python3 "$tool" --compare "$work/$1-run.list" "$work/control-head.list" --root "$root") || status=$?
}
control_inventory() {
  status=0
  out=$(BAZEL="$work/control-bazel" STUB_LOG="$work/control.log" STUB_QUERY="$work/control-query.jsonl" \
    bash "$root/.github/scripts/ci-bazel-jobs.test.sh" every-test-target-in-a-configuration 2>&1) || status=$?
}

echo "case: a manual target held only by a wildcard is MISSING in both proofs"
for wildcard in //... //manual/... //manual:all //manual:\* //manual:all-targets; do
  control_configuration test "[{\"from\":\"text-checks/wildcard\",\"patterns\":[\"$wildcard\",\"//plain:plain_test\"]}]"
  control_graph
  check "$wildcard: graph is readable" "$(is "$status" 0)"
  control_compare manual
  check "$wildcard: a previously executed manual test is MISSING" "$(is "$status:$(contains "$out" "^MISSING${tab}go${tab}manual tags=")" 1:true)"
  control_compare plain
  check "$wildcard: another tag containing manual is not filtered" "$(is "$status" 0)"
  control_inventory
  check "$wildcard: inventory refuses the unrequested manual target" "$(is "$status:$(contains "$out" '//manual:manual: no pattern')" 1:true)"
  check "$wildcard: explicit compile-only target is still held" "$(lacks "$out" '//compile:compile_test: no pattern')"
done

echo "case: explicit manual labels apply across all sets of one configuration"
control_configuration test '[{"from":"text-checks/wildcard","patterns":["//..."]},{"from":"text-checks/named","patterns":["//manual"]}]'
control_graph
check "graph is readable" "$(is "$status" 0)"
check "the wildcard unit holds the manual target named by another set" \
  "$(has "$(cat "$work/control-head.list")" "go${tab}manual tags=- race=off${tab}text-checks/wildcard${tab}//manual:manual")"
control_compare manual
check "the explicitly named manual target remains held" "$(is "$status" 0)"
control_inventory
check "the required inventory keeps explicit manual and compile-only targets" "$(is "$status" 0)"

echo "case: an explicit manual label in another configuration does not enable the wildcard"
control_configuration test '[{"from":"text-checks/wildcard","patterns":["//..."]}]'
jq '.configurations += [{name: "other", command: "build", pattern_sets: [{from: "text-checks/other", patterns: ["//manual"]}]}]' \
  "$root/.github/ci/configurations.json" > "$work/control-config.json"
cp "$work/control-config.json" "$root/.github/ci/configurations.json"
control_graph
check "graph is readable" "$(is "$status" 0)"
control_compare manual
check "a named build holder does not execute the wildcard's manual test" "$(is "$status" 1)"
control_inventory
check "both configurations still contribute their required compile and test labels" "$(is "$status" 0)"

echo "case: a build-only configuration does not cover a previously executed test"
control_configuration build '[{"from":"text-checks/build","patterns":["//...","//manual"]}]'
control_graph
check "graph is readable" "$(is "$status" 0)"
control_compare plain
check "a previously run ordinary test is MISSING" "$(is "$status:$(contains "$out" "^MISSING${tab}go${tab}plain tags=")" 1:true)"
control_compare manual
check "naming a manual target for compilation does not execute it" "$(is "$status" 1)"
control_inventory
check "build-only explicit targets remain in the required inventory" "$(is "$status" 0)"
jq 'del(.configurations[0])' "$root/.github/ci/configurations.json" > "$work/control-config.json"
cp "$work/control-config.json" "$root/.github/ci/configurations.json"
control_inventory
check "removing the compile-only request fails the inventory" "$(is "$status" 1)"
check "the missing compile-only label is named" "$(contains "$out" '//compile:compile_test: no pattern')"

echo "case: negatives preserve ordering and cannot name a manual target"
control_configuration test '[{"from":"text-checks/ordered","patterns":["//...","-//manual:manual","-//plain:plain_test","//plain:plain_test"]}]'
control_graph
check "graph is readable" "$(is "$status" 0)"
control_compare plain
check "a positive after a negative restores the ordinary test" "$(is "$status" 0)"
control_compare manual
check "a negative label is no explicit manual request" "$(is "$status" 1)"
control_configuration test '[{"from":"text-checks/ordered","patterns":["//manual","//plain:plain_test","-//manual:manual"]}]'
control_graph
control_compare manual
check "a later negative removes even an explicit manual label" "$(is "$status" 1)"
control_inventory
check "the inventory also keeps the later subtraction" "$(is "$status" 1)"

echo "case: a test suite falls back to Bazel without bypassing the manual rule"
control_configuration test '[{"from":"text-checks/suite","patterns":["//suite:all_tests"]}]'
control_graph
check "the suite query is readable" "$(is "$status" 0)"
control_compare plain
check "the suite holds its ordinary test" "$(is "$status" 0)"
control_compare manual
check "the suite alone does not explicitly request its manual member" "$(is "$status" 1)"
control_inventory
check "the inventory also refuses the suite's unnamed manual member" "$(is "$status" 1)"
export STUB_FAIL_QUERY=//suite:all_tests
control_graph
check "a failed suite query with valid rows refuses the graph" "$(is "$status" 2)"
check "the graph names the unreadable query" "$(contains "$(cat "$work/err")" 'unreadable control query')"
control_inventory
check "a failed suite query also refuses the inventory" "$(is "$status" 1)"
check "the inventory names the unreadable query" "$(contains "$out" 'unreadable control query')"
export STUB_FAIL_QUERY='tests(//...)'
control_inventory
check "unreadable manual tags cannot pass the inventory" "$(is "$status" 1)"
export STUB_FAIL_QUERY='tests("//...")'
control_graph
check "an unreadable streamed rule list cannot prove coverage" "$(is "$status" 2)"
unset STUB_FAIL_QUERY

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
job${tab}lint${tab}lint${tab}always_run, which runs in every merge group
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
check "a step is held by its job" "$(has "$out" "held${tab}step${tab}Check things${tab}lint${tab}job lint (always_run, which runs in every merge group)")"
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

summary "coverage-list.py reads each shape of a run's record and the head's graph, and compares the two lists"
