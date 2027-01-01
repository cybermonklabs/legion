#!/usr/bin/env bash
# Scratch only (INFRA-10310): the rollback check reads the names that the previous daemon gives at run
# time, such as the indexes claims_architect and claims_release_stopped that store.BuildClaimIndexes
# builds. Stacked on legion #19552 at 21011d4d. One Job: red (the fix's tests on the code of 21011d4d),
# green, five mutants, the check binary on this repository at main, at 21011d4d, at the fix and at the fix
# with a mutant, and the names runtimeNames reads here. The script copies itself out of the tree first,
# because it checks out other commits.
set -uo pipefail
if [[ -z ${SCHEMA_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/schema-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/rt-names-runs.sh .scratch-infra-10310/mutants-rt-names.py .scratch-infra-10310/scratch-names-test.go.txt "$copy/"
  SCHEMA_RUNS_COPY=$copy exec bash "$copy/rt-names-runs.sh" "$@"
fi
pkg=packages/daemon/cmd/migration-rollback-check
unit=//$pkg:migration-rollback-check_test
binary=//$pkg:migration-rollback-check
main=9b6bca36fcc30a85955d6525e5e09632fdfee5d5
base=21011d4d0a8447070b596c467d1e14a01803d6a9
fix=e06177dc997aa80f21b42c0e0dcc8a173a8f71f1
mutants=$SCHEMA_RUNS_COPY/mutants-rt-names.py
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
scratch=$(git rev-parse HEAD)
echo "SCRATCH head=$scratch parents=$(git rev-parse HEAD^1) $(git rev-parse HEAD^2) fix=$fix base=$base main=$main"
for commit in "$main" "$base" "$fix"; do
  git cat-file -e "$commit^{commit}" || { echo "SCRATCH cannot read commit $commit"; exit 70; }
done

P=TestANameThePreviousDaemonGivesAtRunTimeRefuses
A=$P/a_table_of_the_name_of_an_index_that_the_previous_daemon_builds
B=$P/a_table_of_the_name_of_another_index_that_it_builds
C=$P/a_table_of_the_name_of_an_index_that_one_string_creates_and_then_drops
N=$P/a_previous_daemon_with_no_Go_source
K=$P/control:_a_table_of_a_name_that_only_a_test_of_the_source_creates
R=TestRollbackColumnReads
RU=$R/ignores_an_unread_column_and_an_identically_named_column_on_another_table
# Each prediction is the exact set of failed testcase names in the unit target's test.xml.
PRED_red="$P
$A
$B
$C
$N"
PRED_green=""
PRED_mu_nomerge="$P
$A
$B
$C"
PRED_mu_nostrings="$P
$A
$B
$C"
PRED_mu_noguard="$P
$N"
PRED_mu_sharedset="$P
$A
$B
$C"
PRED_mu_tests="$P
$K
$R
$RU"
CASES_WANT=627
MUTANTS="mu_nomerge mu_nostrings mu_noguard mu_sharedset mu_tests"
count() { printf '%s' "$1" | grep -c .; }
echo "PREDICTION red (tests of $fix on main.go, reads.go and sql.go of $base): unit exit 3; $CASES_WANT cases; failed testcases exactly these $(count "$PRED_red"):"
printf '  %s\n' "$PRED_red"
echo "PREDICTION green ($fix): exit 0 for the unit target, //:release_check_daemon_rollback_test, //scripts:bun_test_semantic_line_breaks_guides and //:gazelle_test; $CASES_WANT cases; no failed testcase"
for m in $MUTANTS; do
  var=PRED_$m
  echo "PREDICTION $m ($fix with $(python3 -I "$mutants" --describe "$m")): unit exit 3; failed testcases exactly these $(count "${!var}"):"
  printf '  %s\n' "${!var}"
done
echo "PREDICTION cli: the check binary, run as BINARY $fix PROBE here, where PROBE adds one migration to $fix: at main and at $base exit 0 for each probe; at $fix exit 1 for create table claims_architect and for create table claims_release_stopped, each with the refusal 'creates NAME with no schema', and exit 0 for the control create table runtime_probe_rows; at $fix with mu_nostrings exit 0 for each probe"
NAMES_WANT=claims_architect,claims_release_stopped,commit_probe,legion_session_evidence,omp_session_files,omp_session_files_parts
echo "PREDICTION names: runtimeNames reads exactly these names from the daemon's Go source at $fix: $NAMES_WANT"

cases() {
  python3 -I - "$1" "$2" "$CASES_WANT" <<'PY'
import os, sys, xml.etree.ElementTree as ET
path, name, total = sys.argv[1], sys.argv[2], int(sys.argv[3])
want = set(filter(None, os.environ.get("PRED", "").split("\n")))
try:
    root = ET.parse(path).getroot()
except Exception as error:
    print(f"CASES {name} UNKNOWN: {path}: {error}")
    raise SystemExit(0)
cases = list(root.iter("testcase"))
failed = {c.get("name") for c in cases if c.find("failure") is not None or c.find("error") is not None}
print(f"CASES {name} {len(cases)} cases, {len(failed)} failed")
for case in sorted(failed):
    print(f"CASE {name} FAILED {case}")
new = [c.get("name") for c in cases if c.get("name", "").startswith("TestANameThePreviousDaemonGivesAtRunTimeRefuses")]
print(f"CASES {name} the new test has {len(new)} lines in test.xml")
if not cases:
    print(f"CASES {name} UNKNOWN: test.xml lists no testcase")
elif failed == want and len(cases) == total:
    print(f"CASES {name} MATCH the prediction ({len(want)} failed of {total})")
else:
    if len(cases) != total:
        print(f"CASES {name} MISMATCH {len(cases)} cases, predicted {total}")
    for case in sorted(failed - want):
        print(f"CASES {name} MISMATCH failed, not predicted: {case}")
    for case in sorted(want - failed):
        print(f"CASES {name} MISMATCH predicted, did not fail: {case}")
PY
}

testlogs() {
  printf '%s/%s/migration-rollback-check_test/test.xml' "$(bazel info --config=ci bazel-testlogs 2>/dev/null)" "$pkg"
}

# phase NAME COMMIT MUTANT|-|red TARGET...
phase() {
  local name=$1 commit=$2 mutant=$3
  shift 3
  git checkout -q --force --detach "$commit" || { echo "PHASE $name: cannot check out $commit"; exit 1; }
  if [[ $mutant == red ]]; then
    git checkout "$base" -- "$pkg/main.go" "$pkg/reads.go" "$pkg/sql.go" || { eval "status_$name=UNKNOWN"; return; }
  elif [[ $mutant != - ]]; then
    python3 -I "$mutants" "$pkg" "$mutant" || { eval "status_$name=UNKNOWN"; return; }
  fi
  echo "PHASE $name begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) dirty=$(git status --porcelain --untracked-files=no | wc -l)"
  git status --porcelain --untracked-files=no | sed "s/^/PHASE $name changed /"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$commit" "$@"
  local status=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$status"
  local var=PRED_$name
  PRED=${!var} cases "$(testlogs)" "$name"
  eval "status_$name=$status"
  git checkout -q --force --detach "$commit"
}

phase red "$fix" red "$unit"
phase green "$fix" - "$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test
for m in $MUTANTS; do
  phase "$m" "$fix" "$m" "$unit"
done

# build NAME COMMIT MUTANT|- copies the check binary built at COMMIT, with MUTANT, to $bindir/check-NAME.
build() {
  local name=$1 commit=$2 mutant=$3
  git checkout -q --force --detach "$commit" || { echo "BUILD $name: cannot check out $commit"; return 1; }
  if [[ $mutant != - ]]; then
    python3 -I "$mutants" "$pkg" "$mutant" || return 1
  fi
  echo "BUILD $name begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) dirty=$(git status --porcelain --untracked-files=no | wc -l)"
  bazel build --config=ci "--build_metadata=COMMIT_SHA=$commit" "$binary" || { echo "BUILD $name failed"; git checkout -q --force --detach "$commit"; return 1; }
  local file
  file=$(bazel cquery --config=ci --output=files "$binary" 2>/dev/null | grep -m1 .)
  cp "$(bazel info --config=ci execution_root)/$file" "$bindir/check-$name" || { echo "BUILD $name: cannot copy $file"; return 1; }
  echo "BUILD $name end $(date -u +%FT%TZ): $file sha256 $(sha256sum "$bindir/check-$name" | cut -d' ' -f1)"
  git checkout -q --force --detach "$commit"
}

status_cli=0
declare -A built
build main "$main" - && built[main]=1
build base "$base" - && built[base]=1
build fix "$fix" - && built[fix]=1
build fix_mu_nostrings "$fix" mu_nostrings && built[fix_mu_nostrings]=1

probe_path=packages/daemon/internal/store/migrations/20991231000000_runtime_probe.up.sql
declare -A probe
for pair in "architect:create table claims_architect (id integer);" "stopped:create table claims_release_stopped (id integer);" "control:create table runtime_probe_rows (id integer);"; do
  git checkout -q --force --detach "$fix"
  printf '%s\n' "${pair#*:}" >"$probe_path"
  git add "$probe_path"
  git -c user.name=scratch -c user.email=scratch@example.invalid -c commit.gpgsign=false -c core.hooksPath=/dev/null commit -q -m "scratch probe ${pair%%:*}"
  probe[${pair%%:*}]=$(git rev-parse HEAD)
  echo "PROBE ${pair%%:*} ${probe[${pair%%:*}]}: ${pair#*:}"
done
git checkout -q --force --detach "$fix"
declare -A want_cli=(
  [main:architect]=0 [main:stopped]=0 [main:control]=0
  [base:architect]=0 [base:stopped]=0 [base:control]=0
  [fix:architect]=1 [fix:stopped]=1 [fix:control]=0
  [fix_mu_nostrings:architect]=0 [fix_mu_nostrings:stopped]=0 [fix_mu_nostrings:control]=0
)
declare -A name_of=([architect]=claims_architect [stopped]=claims_release_stopped [control]=runtime_probe_rows)
for b in main base fix fix_mu_nostrings; do
  for p in architect stopped control; do
    if [[ -z ${built[$b]:-} ]]; then
      echo "CLI $b $p UNKNOWN: no binary"
      status_cli=1
      continue
    fi
    out=$("$bindir/check-$b" "$fix" "${probe[$p]}" 2>&1)
    e=$?
    refused=$(printf '%s\n' "$out" | grep -c "creates ${name_of[$p]} with no schema")
    printf '%s\n' "$out" | sed "s/^/CLI $b $p | /"
    w=${want_cli[$b:$p]}
    if [[ $e == "$w" && ($w == 0 && $refused == 0 || $w == 1 && $refused -ge 1) ]]; then
      echo "CLI $b $p MATCH exit=$e refusals=$refused (want exit $w)"
    else
      echo "CLI $b $p MISMATCH exit=$e refusals=$refused (want exit $w)"
      status_cli=1
    fi
  done
done

git checkout -q --force --detach "$fix"
cat "$SCHEMA_RUNS_COPY/scratch-names-test.go.txt" >>"$pkg/rollback_test.go"
echo "PHASE names begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) dirty=$(git status --porcelain --untracked-files=no | wc -l)"
names_log=$RUNNER_TEMP/names.log
bazel test --config=ci --nocache_test_results --test_output=all "--test_filter=^TestScratchRuntimeNames\$" "--test_env=SCRATCH_REPO=$PWD" "$unit" 2>&1 | tee "$names_log"
status_names=${PIPESTATUS[0]}
echo "PHASE names end $(date -u +%FT%TZ) exit=$status_names"
python3 -I - "$names_log" "$NAMES_WANT" <<'PY'
import re, sys
text = open(sys.argv[1], errors="replace").read()
want = set(sys.argv[2].split(","))
found = re.findall(r"SCRATCH RUNTIME NAMES files=(\d+) names=(\d+) list=(\S*)", text)
if not found:
    print("NAMES UNKNOWN: the log holds no SCRATCH RUNTIME NAMES line")
    raise SystemExit(0)
files, count, listed = found[-1]
got = set(filter(None, listed.split(",")))
print(f"NAMES read {count} names from {files} Go files: {','.join(sorted(got))}")
if got == want:
    print("NAMES MATCH the prediction")
else:
    for name in sorted(got - want):
        print(f"NAMES MISMATCH read, not predicted: {name}")
    for name in sorted(want - got):
        print(f"NAMES MISMATCH predicted, not read: {name}")
PY
git checkout -q --force --detach "$scratch"

mut=""
for m in $MUTANTS; do
  var=status_$m
  mut+=" $m=${!var}"
done
echo "VERDICT red=$status_red green=$status_green$mut cli=$status_cli names=$status_names (want red=3 green=0, each mutant 3, cli=0, names=0)"
all=1
[[ $status_red == 3 && $status_green == 0 && $status_cli == 0 && $status_names == 0 ]] || all=0
for m in $MUTANTS; do
  var=status_$m
  [[ ${!var} == 3 ]] || all=0
done
[[ $all == 1 ]]
