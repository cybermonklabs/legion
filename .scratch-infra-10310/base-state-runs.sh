#!/usr/bin/env bash
# Scratch only (INFRA-10310): the rollback replay gives the previous release's store tests their change
# base. One Job: the unit test red at main's code, green, two mutants; then the release runner's
# daemon_rollback step (.github/scripts/release-check-daemon-rollback.sh with GITHUB_ACTIONS=true)
# against legion-v51.0.0, to which main adds the migration 20270101090740_actor_owners, three times: the
# checker of main (red), of the fix (green), and of the fix with the state file removed (control). The
# v51.1.0 release ran the same step against v51.0.0 (job 164497708323). The script copies itself out of
# the tree first, because it checks out other commits.
set -uo pipefail
if [[ -z ${SCHEMA_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/schema-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/base-state-runs.sh .scratch-infra-10310/mutants-base-state.py .scratch-infra-10310/replayed.py "$copy/"
  SCHEMA_RUNS_COPY=$copy exec bash "$copy/base-state-runs.sh" "$@"
fi
pkg=packages/daemon/cmd/migration-rollback-check
unit=//$pkg:migration-rollback-check_test
main=8b5537df8d728b6286f441ae9d10e225ed31f0f9
fix=2e8a860bf5da4e5a765b7607aca972973355cf77
version=51.0.0
previous=2f1a6c395d2bca0947b7140fa8536d0899f9278d
mutants=$SCHEMA_RUNS_COPY/mutants-base-state.py
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
scratch=$(git rev-parse HEAD)
git tag -f "legion-v$version" "$previous" >/dev/null || exit 70
echo "SCRATCH head=$scratch parent=$(git rev-parse HEAD^) fix=$fix main=$main previous=legion-v$version=$(git rev-parse "legion-v$version^{commit}")"
echo "SCRATCH go: $(go version); LEGION_TEST_PG_DSN set: ${LEGION_TEST_PG_DSN:+yes}"
for commit in "$main" "$fix" "$previous"; do
  git cat-file -e "$commit^{commit}" || { echo "SCRATCH cannot read commit $commit"; exit 70; }
done
git merge-base --is-ancestor "$previous" "$main" || { echo "SCRATCH legion-v$version is not in main"; exit 70; }

T=TestADatabaseMainMigratedTakesThisBranchsMigrationsLast
U=TestTheReplayGivesThePreviousStoreTestsTheChangeBaseOfThePreviousRelease
UL="$U/LoadBase_reads_the_previous_release's_migrations"
PRED_unitgreen=""
PRED_mu_noenv="$U"
PRED_mu_nofile="$U
$UL"
count() { printf '%s' "$1" | grep -c .; }
echo "PREDICTION unitred (tests of $fix on replay.go of $main): bazel exit 1, a build failure: the test names writeReplayMigrationBase, replayRunfiles and replayMigrationBase, which main lacks; no test.xml"
echo "PREDICTION unitgreen ($fix): exit 0 for the unit target, //:release_check_daemon_rollback_test, //scripts:bun_test_semantic_line_breaks_guides and //:gazelle_test; no failed testcase; $U and $UL pass"
for m in mu_noenv mu_nofile; do
  var=PRED_$m
  echo "PREDICTION $m ($fix with $(python3 -I "$mutants" --describe "$m")): unit exit 3; failed testcases exactly these $(count "${!var}"):"
  printf '  %s\n' "${!var}"
done
echo "PREDICTION replay_red (the daemon_rollback step with GITHUB_ACTIONS=true, checker of $main): the previous daemon's tests compile; $T fails once on the untouched and once on the candidate-migrated schema, each line of its file 'DAEMON_MIGRATION_BASE_STATE is unset'; the check prints '<store package>/$T not covered: fails on the untouched v$version schema'"
echo "PREDICTION replay_green (checker of $fix): $T passes once on each schema, its line 'this tree adds 0'; the check prints no not-covered line for $T"
echo "PREDICTION replay_control (checker of $fix with mu_nofile committed): $T fails once on each schema, its line 'read daemon migration base state'; the check prints '<store package>/$T not covered: fails on the untouched v$version schema'"
echo "PREDICTION each replay's step exit: not predicted; reported"

cases() {
  python3 -I - "$1" "$2" <<'PY'
import os, sys, xml.etree.ElementTree as ET
path, name = sys.argv[1], sys.argv[2]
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
new = [c.get("name") for c in cases if c.get("name", "").startswith("TestTheReplayGivesThePreviousStoreTests")]
print(f"CASES {name} the new test has {len(new)} lines in test.xml: {new}")
if not cases:
    print(f"CASES {name} UNKNOWN: test.xml lists no testcase")
elif failed == want:
    print(f"CASES {name} MATCH the prediction ({len(want)} failed)")
else:
    for case in sorted(failed - want):
        print(f"CASES {name} MISMATCH failed, not predicted: {case}")
    for case in sorted(want - failed):
        print(f"CASES {name} MISMATCH predicted, did not fail: {case}")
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
    git checkout "$main" -- "$pkg/replay.go" "$pkg/BUILD.bazel" || { eval "status_$name=UNKNOWN"; return; }
  elif [[ $mutant != - ]]; then
    python3 -I "$mutants" "$pkg" "$mutant" || { eval "status_$name=UNKNOWN"; return; }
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
phase mu_noenv "$fix" mu_noenv "$unit"
phase mu_nofile "$fix" mu_nofile "$unit"
# The replays build outside Bazel; the Bazel server's memory goes back to them.
bazel shutdown
echo "SCRATCH bazel shut down $(date -u +%FT%TZ); memory: $(awk '/MemAvailable/{print $2" kB available"}' /proc/meminfo); cgroup max $(cat /sys/fs/cgroup/memory.max 2>/dev/null)"

# replay NAME COMMIT MUTANT|- WANT(pass|fail) MESSAGE runs the release runner's daemon_rollback step on a
# candidate that is COMMIT, with MUTANT committed.
replay() {
  local name=$1 commit=$2 mutant=$3 want=$4 message=$5
  local g=(git -c user.name=scratch -c user.email=scratch@example.invalid -c commit.gpgsign=false -c core.hooksPath=/dev/null)
  git checkout -q --force --detach "$commit" || { echo "REPLAY $name: cannot check out $commit"; eval "status_$name=UNKNOWN"; return; }
  if [[ $mutant != - ]]; then
    python3 -I "$mutants" "$pkg" "$mutant" || { eval "status_$name=UNKNOWN"; return; }
    "${g[@]}" commit -q -am "scratch mutant $mutant" || { eval "status_$name=UNKNOWN"; return; }
  fi
  local candidate log=$RUNNER_TEMP/replay-$name.log
  candidate=$(git rev-parse HEAD)
  echo "REPLAY $name begin $(date -u +%FT%TZ) candidate=$candidate (commit $commit, mutant $mutant); new migrations: $(git diff --name-only --no-renames --diff-filter=A "$previous" HEAD -- ':(glob)packages/daemon/internal/store/migrations/*.up.sql' | tr '\n' ' ')"
  GITHUB_ACTIONS=true TMPDIR=$RUNNER_TEMP .github/scripts/release-check-daemon-rollback.sh "$version" "$candidate" '' 2>&1 | tee "$log"
  local status=${PIPESTATUS[0]}
  echo "REPLAY $name end $(date -u +%FT%TZ) exit=$status"
  python3 -I "$SCHEMA_RUNS_COPY/replayed.py" "$log" "$name" "$want" "$message" "$T" "$version"
  eval "status_$name=$status"
  git checkout -q --force --detach "$scratch"
}

replay replay_red "$main" - fail "DAEMON_MIGRATION_BASE_STATE is unset"
replay replay_green "$fix" - pass "this tree adds 0"
replay replay_control "$fix" mu_nofile fail "read daemon migration base state"
git checkout -q --force --detach "$scratch"

echo "VERDICT unitred=$status_unitred unitgreen=$status_unitgreen mu_noenv=$status_mu_noenv mu_nofile=$status_mu_nofile replay_red=$status_replay_red replay_green=$status_replay_green replay_control=$status_replay_control (want unitred=1 unitgreen=0 mu_noenv=3 mu_nofile=3; replay exits reported; read the REPLAYED lines)"
[[ $status_unitred == 1 && $status_unitgreen == 0 && $status_mu_noenv == 3 && $status_mu_nofile == 3 ]]
