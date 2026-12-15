#!/usr/bin/env bash
# Tests for bazel/coverage-list.py, the comparison that says no test is lost: each of the five
# shapes of a run's record parses to the tests it holds, the steps of a job's log list the tests no
# artifact holds (a go test without -json, a Bun file with no test case, a Lake library, a harness
# a step runs by its path), a Go run keeps every tag it ran under, a record it cannot read fails the
# list and names it, a BEP file of a run under Bazel lists the tests of the targets its legs ran
# under the race flag and tags they ran with, the head's graph gives a unit the tests of the test a
# with_tools_test of it runs and no unit a whole run of a rig part, and --compare passes when every
# test is held, fails naming a test no target of a unit holds, and lists a test the head deleted
# with its reason.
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
#         targets); units.json, text-checks' units as `bazel/bazel-select.sh units` printed them;
#         query.jsonl, `bazel query --output=streamed_jsonproto` of those targets at the head, each
#         rule cut to its name, rule class, srcs, data and args.
# The checkouts each case reads (go.mod files, Go and Python test files, .bazelrc, ci.yaml) are
# written here by hand, under $TMPDIR (mktemp -d honours it), never /tmp by name. A stand-in Bazel
# answers the one query --from-bep asks from query.jsonl, so nothing here reaches Bazel or the
# network.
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

# The checkout the head's jobs are read from: lint and changes run on every change, ci-ok is
# exempt, text-checks is selected by its output; lint runs a test file in a step of its own.
root="$work/root-bep"
mkdir -p "$root/.github/workflows" "$root/scripts"
echo 'test("own", () => {});' > "$root/scripts/own.test.ts"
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
  text-checks:
    needs: changes
    if: ${{ needs.changes.outputs.text_checks == 'true' }}
    runs-on: ubuntu-24.04
    steps:
      - run: echo
  ci-ok:
    needs: [changes, lint, text-checks]
    if: ${{ always() }}
    runs-on: ubuntu-24.04
    steps:
      - run: echo
YAML

# The stand-in Bazel: `query --output=streamed_jsonproto --query_file=<file>`, answered from
# query.jsonl; each query's text is logged. Its graphs have no rig_binaries collector, so the one
# label query --from-graph sends, for the rig's test executables, finds none.
cat > "$work/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[ "${1:-}" = query ] || { echo "stand-in bazel: $* is no query" >&2; exit 2; }
query=
for arg in "$@"; do
  case $arg in
    --query_file=*) query=$(cat "${arg#--query_file=}"); cat "${arg#--query_file=}" >> "$STUB_LOG" ;;
  esac
done
if [[ " $* " == *" --output=label "* ]] && [[ "$query" == 'labels(binaries, '* ]]; then exit 0; fi
[[ " $* " == *" --output=streamed_jsonproto "* ]] || { echo "stand-in bazel: no streamed_jsonproto" >&2; exit 2; }
cat "$STUB_QUERY"
STUB
chmod +x "$work/bazel"

echo "case: a run's BEP files list the tests of the targets its legs ran"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$data/bep/query.jsonl" \
  python3 "$tool" --from-bep "$data/bep" --root "$root" --units "$data/bep/units.json" 2> "$work/err") || status=$?
check "exits 0" "$(is "$status" 0)"
check "says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "a leg run under --config=race lists its package with race on (the canonical command line)" \
  "$(has "$list" "go${tab}packages/envoy/internal/dispatch/api tags=- race=on${tab}text-checks/repository-walks${tab}//packages/envoy/internal/dispatch/api:api_repository_walk_test (leg 1)")"
check "a plain leg lists its packages with race off" \
  "$(has "$list" "go${tab}packages/daemon/internal/textcheck tags=- race=off${tab}text-checks/text-checks${tab}//packages/daemon/internal/textcheck:textcheck_go_list_test (leg 1)")"
check "each Go target's package once: five" "$(is "$(count "$list" "^go${tab}")" 5)"
check "the job's step files hold no test" "$(lacks "$list" "text-checks_steps")"
check "the selected job has a job line with its units" \
  "$(has "$list" "job${tab}text-checks${tab}text-checks${tab}units repository-walks, text-checks")"
check "a job that runs on every change has one" \
  "$(has "$list" "job${tab}lint${tab}lint${tab}always_run, which runs in every merge group")"
check "an exempt job has one" "$(has "$list" "job${tab}ci-ok${tab}ci-ok${tab}CI_OK_EXEMPT, which runs in every merge group")"
check "a test file a step of a job that runs on every change names is that job's" \
  "$(has "$list" "bun${tab}scripts/own.test.ts${tab}lint${tab}its step \"Test the repository's own scripts\" of .github/workflows/ci.yaml")"
check "one query, of the seven targets the legs ran" \
  "$(is "$(grep -o '//[^ )]*' "$work/stub.log" | sort -u | wc -l | tr -d ' ')" 7)"

echo "case: graph and BEP attribute Go and shell service owners to their public labels"
# Hand-written query results follow the macros: service_test -> _run -> Go _inner, or directly
# service_test -> shell _inner. The Go sources and selectors live on the inner and public rules.
cat > "$work/service-query.jsonl" <<'JSON'
{"type":"RULE","rule":{"name":"//plain:plain_test","ruleClass":"go_test","attribute":[{"name":"srcs","stringListValue":["//plain:plain_test.go"]}]}}
{"type":"RULE","rule":{"name":"//db:store_test","ruleClass":"service_test","attribute":[{"name":"test","stringValue":"//db:store_test_run"},{"name":"args","stringListValue":["-test.run=^TestKeep$"]},{"name":"data","stringListValue":["//db:fixture"]}]}}
{"type":"RULE","rule":{"name":"//db:store_test_run","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//bazel/go:service-test-run.sh"]},{"name":"data","stringListValue":["//db:store_test_inner"]}]}}
{"type":"RULE","rule":{"name":"//db:store_test_inner","ruleClass":"go_test","attribute":[{"name":"srcs","stringListValue":["//db:store_test.go"]},{"name":"args","stringListValue":["-test.run=^TestKeep$"]}]}}
{"type":"RULE","rule":{"name":"//shell:db_test","ruleClass":"service_test","attribute":[{"name":"test","stringValue":"//shell:db_test_inner"},{"name":"args","stringListValue":["shell/db.test.sh"]}]}}
{"type":"RULE","rule":{"name":"//shell:db_test_inner","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//bazel/sh:harness.sh"]},{"name":"args","stringListValue":["shell/db.test.sh"]}]}}
JSON
status=0
BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$work/service-query.jsonl" \
  PYTHONDONTWRITEBYTECODE=1 python3 - "$tool" <<'PY' || status=$?
import importlib.util
import sys

spec = importlib.util.spec_from_file_location("coverage_list", sys.argv[1])
coverage = importlib.util.module_from_spec(spec)
spec.loader.exec_module(coverage)
rules = coverage.query_rules('tests("//...")')
owner = rules["//db:store_test"]
assert owner["data"] == ["//db:fixture"], owner
assert owner["args"] == ["-test.run=^TestKeep$"], owner
assert owner["wrapped"]["srcs"] == ["//db:store_test.go"], owner
assert owner["wrapped"]["args"] == ["-test.run=^TestKeep$"], owner
assert rules["//shell:db_test"]["wrapped"]["kind"] == "sh_test"
PY
check "wrapper resolution preserves source data and selectors" "$(is "$status" 0)"
cat > "$work/service-units.json" <<'JSON'
{"text-checks":{"service":{"patterns":["//plain:plain_test","//db:store_test","//shell:db_test"],"runs":[{"steps":[{"flags":["--config=race"]}]}]}}}
JSON
printf 'build:race --@rules_go//go/config:race\n' > "$root/.bazelrc"
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$work/service-query.jsonl" \
  python3 "$tool" --from-graph --root "$root" --units "$work/service-units.json" 2> "$work/err") || status=$?
check "graph listing exits 0" "$(is "$status" 0)"
check "graph keeps plain Go" "$(has "$list" "go${tab}plain tags=- race=on${tab}text-checks/service${tab}//plain:plain_test")"
check "graph attributes wrapped Go to the public owner" "$(has "$list" "go${tab}db tags=- race=on${tab}text-checks/service${tab}//db:store_test")"
check "graph attributes shell service to its public owner" "$(has "$list" "harness${tab}shell/db.test.sh${tab}text-checks/service${tab}//shell:db_test")"
check "graph does not classify shell as Go" "$(lacks "$list" "^go${tab}shell ")"
check "graph does not list the service runner as a harness" "$(lacks "$list" "service-test-run.sh")"
check "graph does not leave wrapped targets unassigned" "$(lacks "$list" "^target${tab}//\\(db:store_test_\\|shell:db_test_inner\\)")"

mkdir -p "$work/service-bep/bazel-bep-text-checks-service-1"
cat > "$work/service-bep/bazel-bep-text-checks-service-1/bep.json" <<'JSON'
{"id":{"structuredCommandLine":{"commandLineLabel":"canonical"}},"structuredCommandLine":{"sections":[{"optionList":{"option":[{"combinedForm":"--@@rules_go+//go/config:tags=integration"},{"combinedForm":"--@@rules_go+//go/config:race=true"}]}}]}}
{"id":{"testResult":{"label":"//plain:plain_test"}},"testResult":{}}
{"id":{"testResult":{"label":"//db:store_test"}},"testResult":{"executionInfo":{"cachedRemotely":true}}}
{"id":{"testResult":{"label":"//shell:db_test"}},"testResult":{}}
JSON
status=0
list=$(BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$work/service-query.jsonl" \
  python3 "$tool" --from-bep "$work/service-bep" --root "$root" --units "$work/service-units.json" 2> "$work/err") || status=$?
check "BEP listing exits 0" "$(is "$status" 0)"
check "BEP keeps plain Go mode" "$(has "$list" "go${tab}plain tags=integration race=on${tab}text-checks/service${tab}//plain:plain_test (leg 1)")"
check "BEP attributes cached wrapped Go to the public owner" "$(has "$list" "go${tab}db tags=integration race=on${tab}text-checks/service${tab}//db:store_test (leg 1)")"
check "BEP attributes shell service to its public owner" "$(has "$list" "harness${tab}shell/db.test.sh${tab}text-checks/service${tab}//shell:db_test (leg 1)")"
check "BEP does not classify shell as Go" "$(lacks "$list" "^go${tab}shell ")"

echo "case: a missing Go service inner is an error, not a clean coverage list"
grep -v '"name":"//db:store_test_inner"' "$work/service-query.jsonl" > "$work/service-missing.jsonl"
status=0
BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$work/service-missing.jsonl" \
  python3 "$tool" --from-bep "$work/service-bep" --root "$root" --units "$work/service-units.json" > /dev/null 2> "$work/err" || status=$?
check "missing inner exits 2" "$(is "$status" 2)"
check "missing inner names the owner" "$(contains "$(cat "$work/err")" "//db:store_test: Go service runner does not hold //db:store_test_inner as a go_test")"

echo "case: a BEP directory that names no unit of the head is refused"
mkdir -p "$work/bep-odd"
cp -r "$data/bep/bazel-bep-text-checks-text-checks-1" "$work/bep-odd/bazel-bep-text-checks-gone-1"
status=0
BAZEL="$work/bazel" STUB_LOG="$work/stub.log" STUB_QUERY="$data/bep/query.jsonl" \
  python3 "$tool" --from-bep "$work/bep-odd" --root "$root" --units "$data/bep/units.json" > /dev/null 2> "$work/err" || status=$?
check "exits 2" "$(is "$status" 2)"
check "names the directory" \
  "$(contains "$(cat "$work/err")" "bazel-bep-text-checks-gone-1: no unit of the head is bazel-bep-<job>-<unit>-<leg> of it")"

# A real graph reader receives Bazel's query output, including manual tags. The fallback response
# models a suite that expands to the same three tests, with a subtraction applied by Bazel.
echo "case: manual tests require an explicit positive label, including across pattern sets"
cat > "$work/manual-query.jsonl" <<'JSON'
{"type":"RULE","rule":{"name":"//manual:plain","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//manual:plain.test.sh"]}]}}
{"type":"RULE","rule":{"name":"//manual:chosen","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//manual:chosen.test.sh"]},{"name":"tags","stringListValue":["manual"]}]}}
{"type":"RULE","rule":{"name":"//manual:idle","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//manual:idle.test.sh"]},{"name":"tags","stringListValue":["manual"]}]}}
JSON
cat > "$work/manual-units.json" <<'JSON'
{
  "text-checks": {
    "wildcard": {"patterns": ["//manual/..."]},
    "explicit": {"patterns": ["//manual:chosen"]},
    "negative": {"patterns": ["//manual/...", "//manual:chosen", "-//manual:chosen"]},
    "cross-set": {"patterns": ["//manual/..."], "named_patterns": ["//manual/...", "//manual:chosen"]},
    "fallback-wildcard": {"patterns": ["//manual/...", "@external//:suite"]},
    "fallback-explicit": {"patterns": ["//manual:chosen", "@external//:suite"]},
    "fallback-negative": {"patterns": ["//manual:chosen", "@external//:suite", "-//manual:chosen"]},
    "fallback-cross-set": {"patterns": ["//manual/...", "@external//:suite"], "named_patterns": ["//manual/...", "@external//:suite", "//manual:chosen"]}
  }
}
JSON
cat > "$work/manual-bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
query=
format=label
for arg in "$@"; do
  case $arg in
    --query_file=*) query=$(cat "${arg#--query_file=}") ;;
    --output=*) format=${arg#--output=} ;;
  esac
done
if [ "$format" = streamed_jsonproto ] && { [ "$query" = 'tests("//...")' ] || [ "$query" = 'set(//manual:chosen)' ]; }; then
  cat "$STUB_QUERY"
elif [ "$format" = label ] && [[ "$query" == 'labels(binaries, '* ]]; then
  : # This graph has no rig_binaries collector.
elif [ "$format" = label ] && [[ "$query" == *'@external//:suite'* ]]; then
  printf '%s\n' '//manual:plain' '//manual:idle'
  if [[ "$query" != *'- "//manual:chosen"'* ]]; then printf '%s\n' '//manual:chosen'; fi
else
  echo "stand-in bazel: unexpected $format query $query" >&2
  exit 2
fi
STUB
chmod +x "$work/manual-bazel"
status=0
list=$(BAZEL="$work/manual-bazel" STUB_QUERY="$work/manual-query.jsonl" \
  python3 "$tool" --from-graph --root "$root" --units "$work/manual-units.json" 2> "$work/err") || status=$?
check "manual graph inventory exits 0" "$(is "$status" 0)"
check "manual graph inventory says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "a wildcard holds the ordinary test" \
  "$(has "$list" "harness${tab}manual/plain.test.sh${tab}text-checks/wildcard${tab}//manual:plain")"
check "a wildcard does not hold a manual test" "$(lacks "$list" "^harness${tab}manual/chosen.test.sh${tab}text-checks/wildcard${tab}")"
check "an explicit positive holds the manual test" \
  "$(has "$list" "harness${tab}manual/chosen.test.sh${tab}text-checks/explicit${tab}//manual:chosen")"
check "a negative removes the explicitly named manual test" "$(lacks "$list" "^harness${tab}manual/chosen.test.sh${tab}text-checks/negative${tab}")"
check "subtraction retains the ordinary test" \
  "$(has "$list" "harness${tab}manual/plain.test.sh${tab}text-checks/negative${tab}//manual:plain")"
check "a positive in another set opts the manual test into a wildcard" \
  "$(has "$list" "harness${tab}manual/chosen.test.sh${tab}text-checks/cross-set${tab}//manual:chosen")"
check "fallback keeps the ordinary test" \
  "$(has "$list" "harness${tab}manual/plain.test.sh${tab}text-checks/fallback-wildcard${tab}//manual:plain")"
check "fallback filters a wildcard-only manual test" "$(lacks "$list" "^harness${tab}manual/chosen.test.sh${tab}text-checks/fallback-wildcard${tab}")"
check "fallback retains an explicitly named manual test" \
  "$(has "$list" "harness${tab}manual/chosen.test.sh${tab}text-checks/fallback-explicit${tab}//manual:chosen")"
check "fallback retains subtraction" "$(lacks "$list" "^harness${tab}manual/chosen.test.sh${tab}text-checks/fallback-negative${tab}")"
check "fallback subtraction retains the ordinary test" \
  "$(has "$list" "harness${tab}manual/plain.test.sh${tab}text-checks/fallback-negative${tab}//manual:plain")"
check "fallback honors an explicit positive in another set" \
  "$(has "$list" "harness${tab}manual/chosen.test.sh${tab}text-checks/fallback-cross-set${tab}//manual:chosen")"
check "a manual test named by no unit stays under no-unit" \
  "$(has "$list" "harness${tab}manual/idle.test.sh${tab}no-unit${tab}//manual:idle")"
check "the unheld manual target is reported under no-unit" \
  "$(has "$list" "target${tab}//manual:idle${tab}no-unit${tab}a test target in no job's unit")"

echo "case: a BEP event records an executed manual test even under a wildcard unit"
mkdir -p "$work/manual-bep/bazel-bep-text-checks-wildcard-1"
printf '%s\n' '{"id":{"testResult":{"label":"//manual:chosen","run":1,"shard":1,"attempt":1}},"testResult":{"status":"PASSED"}}' \
  > "$work/manual-bep/bazel-bep-text-checks-wildcard-1/bep.json"
status=0
list=$(BAZEL="$work/manual-bazel" STUB_QUERY="$work/manual-query.jsonl" \
  python3 "$tool" --from-bep "$work/manual-bep" --root "$root" --units "$work/manual-units.json" 2> "$work/err") || status=$?
check "manual BEP inventory exits 0" "$(is "$status" 0)"
check "manual BEP inventory says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "the BEP reader keeps the manual test that actually ran" \
  "$(has "$list" "harness${tab}manual/chosen.test.sh${tab}text-checks/wildcard${tab}//manual:chosen (leg 1)")"

# A with_tools_test (bazel/tools/defs.bzl) runs the manual test of its data whole, so the unit that
# holds the wrapper runs that test's tests, under the unit's own modes. A rig_binaries collector
# (packages/daemon/rig_binaries.bzl) in a held target's deps gives the skill-scenario rig test
# executables it runs cases of: they run in a job, but no unit runs their tests whole. The
# controls stay under no-unit: a manual test only a wildcard reaches, a manual test in the data of
# a held target that is no wrapper, and the part of a collector only an unheld target reaches. The
# stand-in answers the graph from wrapper-query.jsonl, the rig query with the parts of each
# collector whose holder the deps it asks of name, and --from-bep's two queries; each query's text
# is logged.
echo "case: a with_tools_test's wrapped test is its unit's, and a held collector's rig parts are no unit's full run"
root="$work/root-wrappers"
cp -r "$work/root-bep" "$root"
printf 'build:race --@rules_go//go/config:race\n' > "$root/.bazelrc"
cat > "$work/wrapper-query.jsonl" <<'JSON'
{"type":"RULE","rule":{"name":"//tools/ci:ci_test","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//bazel/tools:with-tools.sh"]},{"name":"data","stringListValue":["//tools/ci:ci_test_inner","//bazel/tools:go_sdk"]}]}}
{"type":"RULE","rule":{"name":"//tools/ci:ci_test_inner","ruleClass":"go_test","attribute":[{"name":"srcs","stringListValue":["//tools/ci:ci_test.go"]},{"name":"tags","stringListValue":["manual"]}]}}
{"type":"RULE","rule":{"name":"//tools/other:other_test","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//tools/other:other.test.sh"]},{"name":"data","stringListValue":["//tools/other:data_test"]}]}}
{"type":"RULE","rule":{"name":"//tools/other:data_test","ruleClass":"go_test","attribute":[{"name":"srcs","stringListValue":["//tools/other:data_test.go"]},{"name":"tags","stringListValue":["manual"]}]}}
{"type":"RULE","rule":{"name":"//tools/idle:idle_test","ruleClass":"go_test","attribute":[{"name":"srcs","stringListValue":["//tools/idle:idle_test.go"]},{"name":"tags","stringListValue":["manual"]}]}}
{"type":"RULE","rule":{"name":"//packages/pi:rig_test","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//packages/pi:rig.test.sh"]}]}}
{"type":"RULE","rule":{"name":"//packages/daemon/api:rig_binary","ruleClass":"go_test","attribute":[{"name":"srcs","stringListValue":["//packages/daemon/api:api_test.go"]},{"name":"tags","stringListValue":["manual"]}]}}
{"type":"RULE","rule":{"name":"//packages/web:rig_test","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//packages/web:rig.test.sh"]},{"name":"tags","stringListValue":["manual"]}]}}
{"type":"RULE","rule":{"name":"//packages/daemon/web:rig_binary","ruleClass":"go_test","attribute":[{"name":"srcs","stringListValue":["//packages/daemon/web:web_test.go"]},{"name":"tags","stringListValue":["manual"]}]}}
JSON
cat > "$work/wrapper-units.json" <<'JSON'
{
  "text-checks": {
    "tools": {"patterns": ["//tools/..."], "runs": [{"steps": [{"command": "test", "flags": ["--config=race"]}]}]},
    "packages": {"patterns": ["//packages/..."]}
  }
}
JSON
cat > "$work/wrapper-bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
query=
format=label
for arg in "$@"; do
  case $arg in
    --query_file=*) query=$(cat "${arg#--query_file=}") ;;
    --output=*) format=${arg#--output=} ;;
  esac
done
printf '%s\n' "$query" >> "$STUB_LOG"
rule() { grep -F "\"name\":\"$1\"," "$STUB_QUERY"; }
if [ "$format" = streamed_jsonproto ] && [ "$query" = 'tests("//...")' ]; then
  cat "$STUB_QUERY"
elif [ "$format" = streamed_jsonproto ] && [ "$query" = 'set(//tools/ci:ci_test)' ]; then
  rule //tools/ci:ci_test
elif [ "$format" = streamed_jsonproto ] && [[ "$query" == 'tests(set('*'//tools/ci:ci_test_inner'*'))' ]]; then
  rule //tools/ci:ci_test_inner
elif [ "$format" = label ] && [[ "$query" == 'labels(binaries, kind("^rig_binaries rule$", deps(set('*'))))' ]]; then
  # Bazel's answer: the parts of each collector in the deps of the targets the query names.
  if [[ "$query" == *'//packages/pi:rig_test'* ]]; then echo //packages/daemon/api:rig_binary; fi
  if [[ "$query" == *'//packages/web:rig_test'* ]]; then echo //packages/daemon/web:rig_binary; fi
else
  echo "stand-in bazel: unexpected $format query $query" >&2
  exit 2
fi
STUB
chmod +x "$work/wrapper-bazel"
status=0
list=$(BAZEL="$work/wrapper-bazel" STUB_LOG="$work/wrapper-stub.log" STUB_QUERY="$work/wrapper-query.jsonl" \
  python3 "$tool" --from-graph --root "$root" --units "$work/wrapper-units.json" 2> "$work/err") || status=$?
check "wrapper graph inventory exits 0" "$(is "$status" 0)"
check "wrapper graph inventory says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "the wrapped manual test's package is the wrapper's unit's, under that unit's race flag" \
  "$(has "$list" "go${tab}tools/ci tags=- race=on${tab}text-checks/tools${tab}//tools/ci:ci_test_inner run by //tools/ci:ci_test")"
check "the wrapped test is no unheld target" "$(lacks "$list" "^target${tab}//tools/ci:ci_test_inner${tab}")"
check "its package is not under no-unit" "$(lacks "$list" "^go${tab}tools/ci [^${tab}]*${tab}no-unit${tab}")"
check "a held collector's rig part is no unheld target" "$(lacks "$list" "^target${tab}//packages/daemon/api:rig_binary${tab}")"
check "no line, of a unit or of no-unit, says the rig part's package ran whole" "$(lacks "$list" "^go${tab}packages/daemon/api ")"
check "one rig query for the listing, though two units hold targets" \
  "$(is "$(count "$(cat "$work/wrapper-stub.log")" '^labels(binaries, ')" 1)"
check "a manual test only a wildcard reaches, which no wrapper runs and no collector gives the rig, is an unheld target" \
  "$(has "$list" "target${tab}//tools/idle:idle_test${tab}no-unit${tab}a test target in no job's unit")"
check "its package is under no-unit" "$(has "$list" "go${tab}tools/idle tags=- race=off${tab}no-unit${tab}//tools/idle:idle_test")"
check "a manual test in the data of a held target that is no wrapper is an unheld target" \
  "$(has "$list" "target${tab}//tools/other:data_test${tab}no-unit${tab}a test target in no job's unit")"
check "no unit holds its package" "$(lacks "$list" "^go${tab}tools/other [^${tab}]*${tab}text-checks/")"
check "a rig part whose collector only an unheld target reaches is an unheld target" \
  "$(has "$list" "target${tab}//packages/daemon/web:rig_binary${tab}no-unit${tab}a test target in no job's unit")"
printf '%s\n' "$list" > "$work/wrapper-head.list"
printf 'go\ttools/ci tags=- race=on\ttext-checks\ttext-checks / text-checks: go-test-events-1/tools.jsonl\n' > "$work/wrapper-run.list"
status=0
out=$(python3 "$tool" --compare "$work/wrapper-run.list" "$work/wrapper-head.list" --root "$root") || status=$?
check "--compare passes a run of the wrapped test's package" "$(is "$status" 0)"
check "it is held by the wrapper's unit" \
  "$(has "$out" "held${tab}go${tab}tools/ci tags=- race=on${tab}text-checks${tab}text-checks/tools //tools/ci:ci_test_inner run by //tools/ci:ci_test")"

echo "case: a BEP event of a with_tools_test lists the tests of the test it ran"
mkdir -p "$work/wrapper-bep/bazel-bep-text-checks-tools-1"
printf '%s\n' '{"id":{"testResult":{"label":"//tools/ci:ci_test","run":1,"shard":1,"attempt":1}},"testResult":{"status":"PASSED"}}' \
  > "$work/wrapper-bep/bazel-bep-text-checks-tools-1/bep.json"
status=0
list=$(BAZEL="$work/wrapper-bazel" STUB_LOG="$work/wrapper-stub.log" STUB_QUERY="$work/wrapper-query.jsonl" \
  python3 "$tool" --from-bep "$work/wrapper-bep" --root "$root" --units "$work/wrapper-units.json" 2> "$work/err") || status=$?
check "wrapper BEP inventory exits 0" "$(is "$status" 0)"
check "wrapper BEP inventory says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "the wrapped test's package is the leg's, under the flags the leg ran with" \
  "$(has "$list" "go${tab}tools/ci tags=- race=off${tab}text-checks/tools${tab}//tools/ci:ci_test_inner run by //tools/ci:ci_test (leg 1)")"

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

echo "case: native-output jobs need no unit, while graph-backed jobs still do"
root="$work/root-native"
cp -R "$script_dir/testdata/coverage-list-native" "$root"
mkdir -p "$root/.github/scripts" "$root/scripts" "$work/native-bin"
cp "$script_dir/../.github/scripts/"{go_legs,go_build_tags}.py "$root/.github/scripts/"
touch "$root/scripts/own.test.sh" "$root/scripts/modelled.test.sh" "$root/scripts/full.test.sh"

echo "case: native declarations retain manifest identities with a projected matrix and dynamic leg count"
status=0
declarations=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$tool" "$root" <<'PY'
import importlib.util
import json
from pathlib import Path
import sys
import yaml

spec = importlib.util.spec_from_file_location("coverage_list", sys.argv[1])
coverage = importlib.util.module_from_spec(spec)
spec.loader.exec_module(coverage)
checkout = coverage.Checkout(Path(sys.argv[2]))
document = yaml.safe_load((checkout.root / ".github/workflows/ci.yaml").read_text())
# The real envoy-go-race-docs command has this combination: projected matrix.leg with
# strategy.job-total passed to go_legs.py before the race_memory.py/go test pipeline.
document["jobs"]["race"]["strategy"]["matrix"]["leg"] = document["jobs"]["projected"]["strategy"]["matrix"]["leg"]
steps = [step for _, step in coverage.job_steps(
    checkout, document, "race", ".github/workflows/ci.yaml", set(), native_only=True)]

def unexpected_inventory(*args):
    raise AssertionError("declaration inventory must not execute a projected leg")

coverage.native_command = unexpected_inventory
rows = set()
for step in steps:
    rows |= coverage.native_step_tests(checkout, step, list_live=False)
assert rows == {("go-lister", ("mod", "race", ()))}, rows
step = steps[0]
for flag in ("--skip", "-skip"):
    skipped = dict(step, run=step["run"] + f" {flag} '^TestOne$'")
    assert coverage.native_step_tests(checkout, skipped, list_live=False) == {
        ("go-lister", ("mod", "race", ("^TestOne$",)))}
unresolved = dict(step, run=step["run"].replace("mod race", "mod ${{ inputs.job }}"))
try:
    coverage.native_step_tests(checkout, unresolved, list_live=False)
except coverage.Failed:
    pass
else:
    raise AssertionError("an unresolved manifest identity must not declare native coverage")
print(json.dumps(sorted(rows), separators=(",", ":")))
PY
) || status=$?
check "the declaration path accepts the real dynamic-count shape without running Go" "$(is "$status" 0)"
check "the declaration retains the manifest module/job identity" \
  "$(is "$declarations" '[["go-lister",["mod","race",[]]]]')"
touch "$root/scripts/helper.py"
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
  'tests("//...")'|'tests("//scripts:modelled_test")')
    case "$format" in
      streamed_jsonproto)
        printf '%s\n' '{"type":"RULE","rule":{"name":"//scripts:modelled_test","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//scripts:modelled.test.sh"]}]}}'
        if [ "$query" = 'tests("//...")' ]; then
          printf '%s\n' \
            '{"type":"RULE","rule":{"name":"//packages/dispatch:e2e_ask_card","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//bazel/sh:checkout.sh"]},{"name":"args","stringListValue":["--in","packages/dispatch","--","bun","run","e2e:ask-card:run"]}]}}' \
            '{"type":"RULE","rule":{"name":"//scripts:checkout_test","ruleClass":"sh_test","attribute":[{"name":"srcs","stringListValue":["//bazel/sh:checkout.sh"]},{"name":"args","stringListValue":["--in","scripts","--","bash","-c","'\''./own.test.sh && python3 helper.py'\''"]}]}}'
        fi
        ;;
      label)
        printf '%s\n' '//scripts:modelled_test'
        if [ "$query" = 'tests("//...")' ]; then
          printf '%s\n' '//packages/dispatch:e2e_ask_card' '//scripts:checkout_test'
        fi
        ;;
      *) echo "stand-in bazel: unsupported output $format" >&2; exit 2 ;;
    esac
    ;;
  'labels(binaries, '*) ;; # This graph has no rig_binaries collector.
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
check "native callers without units exit 0" "$(is "$status" 0)"
check "native listing says nothing on stderr" "$(is "$(cat "$work/err")" "")"
check "both plain legs' packages are held" "$(is "$(count "$list" "^go${tab}mod/[ab] tags=- race=off${tab}plain${tab}")" 2)"
check "the real lister's last leg includes a package absent from its assignment file" \
  "$(contains "$list" "^go${tab}mod/fresh tags=- race=off${tab}plain${tab}")"
check "the split race pipeline preserves its build mode" \
  "$(contains "$list" "^go${tab}mod/docs tags=- race=on${tab}race${tab}")"
check "a projected PR matrix inventories both full-manifest legs" \
  "$(is "$(count "$list" "^go${tab}mod/[ab] tags=- race=off${tab}projected${tab}")" 2)"
check "a projected PR matrix retains the package assigned dynamically to the last full leg" \
  "$(contains "$list" "^go${tab}mod/fresh tags=- race=off${tab}projected${tab}")"
check "a native Bun script expands to its files" "$(contains "$list" "^bun${tab}lib/kept.test.ts${tab}plain${tab}")"
check "its native exclusion remains an exclusion" "$(lacks "$list" "^bun${tab}lib/skip.test.ts${tab}")"
check "native Python modules are held" "$(contains "$list" "^python${tab}kept_test${tab}plain${tab}")"
check "native harnesses are held" "$(contains "$list" "^harness${tab}scripts/own.test.sh${tab}plain${tab}")"
check "a non-Playwright checkout step still holds the shell script its quoted command names" \
  "$(has "$list" "harness${tab}scripts/own.test.sh${tab}no-unit${tab}//scripts:checkout_test")"
check "it still holds another file its quoted command names" \
  "$(has "$list" "harness${tab}scripts/helper.py${tab}no-unit${tab}//scripts:checkout_test")"
check "a cross-output replacement term leaves the browser caller native and PR-only" \
  "$(contains "$list" "^job${tab}browser${tab}browser${tab}native fallback, pull-request-only;")"
check "Playwright lists both actual projects" "$(is "$(count "$list" "^browser${tab}web/e2e/ask.e2e.ts project=.*${tab}browser${tab}")" 2)"
check "modelled siblings are not counted as native execution" "$(lacks "$list" "^harness${tab}scripts/modelled.test.sh${tab}browser${tab}")"
check "a full-lane-only native job is not counted for the PR caller" "$(lacks "$list" "^harness${tab}scripts/full.test.sh${tab}browser${tab}")"
printf '{}\n' > "$work/no-units.json"
status=0
native_list "$work/no-units.json" > /dev/null 2> "$work/err" || status=$?
check "the graph-backed caller without a unit exits 1" "$(is "$status" 1)"
check "it names the graph-backed output and job" "$(contains "$(cat "$work/err")" "graph: graph-backed output graph has no Bazel unit")"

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
env:
  CI_OK_EXEMPT: '[]'
jobs:
  changes:
    outputs:
      dispatch_browser_pr: ${{ steps.select.outputs.dispatch_browser_pr }}
  dispatch-browser-pr:
    if: needs.changes.outputs.pull_request == 'true' && needs.changes.outputs.dispatch_browser_pr == 'true'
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
check "the browser caller is held by its ask-card unit, not a native fallback" \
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
