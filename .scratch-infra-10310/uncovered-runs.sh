#!/usr/bin/env bash
# Scratch only (INFRA-10310): the rollback check counts and names the previous tests it does not cover,
# and the previous test TestALaunchFromBeforeTheUpgradeIsMarkedAndTheFirstRecordedBranchStands passes in
# the replay once its release holds INFRA-3570's repair. One Job: the unit tests red at main's replay.go,
# green, four mutants; then the release runner's daemon_rollback step with GITHUB_ACTIONS=true four times:
# main's check against legion-v51.0.0 (red), the fix's check against legion-v51.0.0 (the count), the fix's
# check against legion-v55.1.0 (the repaired test passes), and against a stand-in release that is the fix
# with the test recording its launch through today's ReserveTaskLaunch again (control). The script copies
# itself out of the tree first, because it checks out other commits.
set -uo pipefail
if [[ -z ${SCHEMA_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/schema-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/uncovered-runs.sh .scratch-infra-10310/mutants-uncovered.py .scratch-infra-10310/replayed-uncovered.py "$copy/"
  SCHEMA_RUNS_COPY=$copy exec bash "$copy/uncovered-runs.sh" "$@"
fi
pkg=packages/daemon/cmd/migration-rollback-check
unit=//$pkg:migration-rollback-check_test
main=709f503204d79d212237b75e36d91a115e6e3ef3
fix=85dc21a3f6b37177f094f877534517eec97dc6a3
v51=2f1a6c395d2bca0947b7140fa8536d0899f9278d
v55=4a91fe9a680d57f76956b2c0bd4a4dc0c4a16790
mutants=$SCHEMA_RUNS_COPY/mutants-uncovered.py
probe_path=packages/daemon/internal/store/migrations/20991231000000_replay_probe.up.sql
g=(git -c user.name=scratch -c user.email=scratch@example.invalid -c commit.gpgsign=false -c core.hooksPath=/dev/null)
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
scratch=$(git rev-parse HEAD)
for commit in "$main" "$fix" "$v51" "$v55"; do
  git cat-file -e "$commit^{commit}" || { echo "SCRATCH cannot read commit $commit"; exit 70; }
done
git tag -f legion-v51.0.0 "$v51" >/dev/null && git tag -f legion-v55.1.0 "$v55" >/dev/null || exit 70
echo "SCRATCH head=$scratch parent=$(git rev-parse HEAD^) fix=$fix main=$main v51.0.0=$v51 v55.1.0=$v55"
echo "SCRATCH go: $(go version); LEGION_TEST_PG_DSN set: ${LEGION_TEST_PG_DSN:+yes}"

P=TestComparePublishedReplayRuns
A=TestAFailureOnBothSchemasDropsOnlyTheRunsOwnNoise
U=TestTheReplayEndsWithTheCountAndNamesOfWhatItDoesNotCover
# A prediction lists failed testcase names; NAME/* stands for one or more subtests of NAME.
PRED_unitgreen=""
PRED_mu_nocall="$P
$P/*
$A
$A/*"
PRED_mu_nopackage="$P
$P/a_package's_own_framing,_summaries_and_database_names_differ_only_in_their_numbers"
PRED_mu_nowarning="$U
$U/a_test_and_a_package_on_GitHub_Actions
$U/a_name_with_a_percent_sign_and_a_line_break_on_GitHub_Actions"
PRED_mu_noescape="$U
$U/a_name_with_a_percent_sign_and_a_line_break_on_GitHub_Actions"
L=TestALaunchFromBeforeTheUpgradeIsMarkedAndTheFirstRecordedBranchStands
D=TestADatabaseMainMigratedTakesThisBranchsMigrationsLast
M='does not exist (SQLSTATE 42703)'
echo "PREDICTION unitred (tests of $fix on replay.go of $main): bazel exit 1, a build failure: the tests name reportUncovered, which main lacks; no test.xml"
echo "PREDICTION unitgreen ($fix): exit 0 for the unit target, //:release_check_daemon_rollback_test, //scripts:bun_test_semantic_line_breaks_guides and //:gazelle_test; no failed testcase"
for m in mu_nocall mu_nopackage mu_nowarning mu_noescape; do
  var=PRED_$m
  echo "PREDICTION $m ($fix with $(python3 -I "$mutants" --describe "$m")): unit exit 3; failed testcases exactly:"
  printf '  %s\n' "${!var}"
done
echo "PREDICTION replay_mainred (the step with GITHUB_ACTIONS=true, main's check, previous legion-v51.0.0): $L fails once on each schema, each of its lines '$M'; the check prints its not-covered line; no count line and no warning"
echo "PREDICTION replay_count (the fix's check, previous legion-v51.0.0): as replay_mainred, and the comparison ends with one count line '2 ...: <store>/$D, <store>/$L' and the same words as a warning annotation"
echo "PREDICTION replay_fixed (the fix's check, previous legion-v55.1.0, candidate the fix plus one probe migration): $L passes once on each schema with no line of its own; no not-covered line for it; one count line '1 ...: <store>/$D' and the same warning"
echo "PREDICTION replay_control (the fix's check, previous a stand-in release legion-v900.0.0 that is the fix with $(python3 -I "$mutants" --describe mu_launchcontrol), candidate it plus one probe migration): $L fails once on each schema, each of its lines '$M'; its not-covered line; one count line '2 ...: <store>/$D, <store>/$L' and the same warning"
echo "PREDICTION each replay's step exit: not predicted; reported"

cases() {
  python3 -I - "$1" "$2" <<'PY'
import os, sys, xml.etree.ElementTree as ET
path, name = sys.argv[1], sys.argv[2]
pred = [p for p in os.environ.get("PRED", "").split("\n") if p]
exact = {p for p in pred if not p.endswith("/*")}
groups = [p[:-1] for p in pred if p.endswith("/*")]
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
new = [c.get("name") for c in cases if c.get("name", "").startswith("TestTheReplayEndsWithTheCountAndNames")]
print(f"CASES {name} the new test has {len(new)} lines in test.xml")
stray = sorted(f for f in failed if f not in exact and not any(f.startswith(g) for g in groups))
missing = sorted(exact - failed)
empty = sorted(g + "*" for g in groups if not any(f.startswith(g) for f in failed))
for g in groups:
    print(f"CASES {name} group {g}* failed: {sum(f.startswith(g) for f in failed)}")
if not cases:
    print(f"CASES {name} UNKNOWN: test.xml lists no testcase")
elif not stray and not missing and not empty:
    print(f"CASES {name} MATCH the prediction ({len(failed)} failed)")
else:
    for f in stray:
        print(f"CASES {name} MISMATCH failed, not predicted: {f}")
    for f in missing + empty:
        print(f"CASES {name} MISMATCH predicted, did not fail: {f}")
PY
}

testxml() {
  printf '%s/%s/migration-rollback-check_test/test.xml' "$(bazel info --config=ci bazel-testlogs 2>/dev/null)" "$pkg"
}

# phase NAME COMMIT MUTANT|-|red TARGET...
phase() {
  local name=$1 commit=$2 mutant=$3
  shift 3
  git checkout -q --force --detach "$commit" || { echo "PHASE $name: cannot check out $commit"; exit 1; }
  if [[ $mutant == red ]]; then
    git checkout "$main" -- "$pkg/replay.go" || { eval "status_$name=UNKNOWN"; return; }
  elif [[ $mutant != - ]]; then
    python3 -I "$mutants" . "$mutant" || { eval "status_$name=UNKNOWN"; return; }
  fi
  rm -f "$(testxml)"
  echo "PHASE $name begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) dirty=$(git status --porcelain --untracked-files=no | wc -l)"
  git status --porcelain --untracked-files=no | sed "s/^/PHASE $name changed /"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$commit" "$@"
  local status=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$status"
  if [[ $mutant == red ]]; then
    if [[ -e $(testxml) ]]; then echo "CASES $name a test.xml exists"; else echo "CASES $name no test.xml, as predicted"; fi
  else
    local var=PRED_$name
    PRED=${!var} cases "$(testxml)" "$name"
  fi
  eval "status_$name=$status"
  git checkout -q --force --detach "$commit"
}

phase unitred "$fix" red "$unit"
phase unitgreen "$fix" - "$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test
phase mu_nocall "$fix" mu_nocall "$unit"
phase mu_nopackage "$fix" mu_nopackage "$unit"
phase mu_nowarning "$fix" mu_nowarning "$unit"
phase mu_noescape "$fix" mu_noescape "$unit"
# The replays build outside Bazel; the Bazel server's memory goes back to them.
bazel shutdown
echo "SCRATCH bazel shut down $(date -u +%FT%TZ); cgroup max $(cat /sys/fs/cgroup/memory.max 2>/dev/null)"

# replay NAME VERSION CANDIDATE WANT MESSAGE SUMMARY runs the release runner's daemon_rollback step.
replay() {
  local name=$1 version=$2 candidate=$3 want=$4 message=$5 summary=$6 log=$RUNNER_TEMP/replay-$1.log
  git checkout -q --force --detach "$candidate" || { echo "REPLAY $name: cannot check out $candidate"; eval "status_$name=UNKNOWN"; return; }
  echo "REPLAY $name begin $(date -u +%FT%TZ) previous=legion-v$version=$(git rev-parse "legion-v$version^{commit}") candidate=$candidate; new migrations: $(git diff --name-only --no-renames --diff-filter=A "legion-v$version" HEAD -- ':(glob)packages/daemon/internal/store/migrations/*.up.sql' | tr '\n' ' ')"
  GITHUB_ACTIONS=true TMPDIR=$RUNNER_TEMP .github/scripts/release-check-daemon-rollback.sh "$version" "$candidate" '' 2>&1 | tee "$log"
  local status=${PIPESTATUS[0]}
  echo "REPLAY $name end $(date -u +%FT%TZ) exit=$status"
  python3 -I "$SCHEMA_RUNS_COPY/replayed-uncovered.py" "$log" "$name" "$want" "$message" "$summary" "$version"
  eval "status_$name=$status"
  git checkout -q --force --detach "$scratch"
}

# probe COMMIT prints a new commit that adds one migration to COMMIT.
probe() {
  git checkout -q --force --detach "$1" || return 1
  printf 'create table replay_probe_rows (id integer);\n' >"$probe_path"
  git add "$probe_path" && "${g[@]}" commit -q -m "scratch probe migration" && git rev-parse HEAD
}

replay replay_mainred 51.0.0 "$main" fail "$M" absent
replay replay_count 51.0.0 "$fix" fail "$M" "$D,$L"
fixed=$(probe "$fix") || { echo "SCRATCH cannot make the probe commit on $fix"; exit 70; }
replay replay_fixed 55.1.0 "$fixed" pass "" "$D"
git checkout -q --force --detach "$fix" && python3 -I "$mutants" . mu_launchcontrol && "${g[@]}" commit -q -am "scratch stand-in release: mu_launchcontrol" || { echo "SCRATCH cannot make the stand-in release"; exit 70; }
standin=$(git rev-parse HEAD)
git tag -f legion-v900.0.0 "$standin" >/dev/null || exit 70
echo "SCRATCH stand-in release legion-v900.0.0=$standin: $(git diff --stat "$fix" "$standin" | tail -n 1)"
control=$(probe "$standin") || { echo "SCRATCH cannot make the probe commit on $standin"; exit 70; }
replay replay_control 900.0.0 "$control" fail "$M" "$D,$L"
git checkout -q --force --detach "$scratch"

echo "VERDICT unitred=$status_unitred unitgreen=$status_unitgreen mu_nocall=$status_mu_nocall mu_nopackage=$status_mu_nopackage mu_nowarning=$status_mu_nowarning mu_noescape=$status_mu_noescape replay_mainred=$status_replay_mainred replay_count=$status_replay_count replay_fixed=$status_replay_fixed replay_control=$status_replay_control (want unitred=1 unitgreen=0 each mutant 3; replay exits reported; read the REPLAYED lines)"
[[ $status_unitred == 1 && $status_unitgreen == 0 && $status_mu_nocall == 3 && $status_mu_nopackage == 3 && $status_mu_nowarning == 3 && $status_mu_noescape == 3 ]]
