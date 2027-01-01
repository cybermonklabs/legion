#!/usr/bin/env bash
# Scratch only (INFRA-10310): one Job for #21073 round 2 and #20851 round 3.
# #21073: the count fix red at the merge's replay.go, green on four targets, a mutant of the singular form,
# the main merge alone, and two release-runner replays with a probe migration that has its tree fences.
# #20851: the main merge and its control without the resolution, red and green for L2 and nit 1, the head
# on four targets. Both heads merged together, and the #20733 overlap resolution. //:gazelle_test at main
# is the control for the gazelle results. The script copies itself out of the tree first, because it
# checks out other commits.
set -uo pipefail
if [[ -z ${R4_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/r4-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/r4-runs.sh .scratch-infra-10310/mutants-r4.py .scratch-infra-10310/replayed-r4.py "$copy/"
  R4_RUNS_COPY=$copy exec bash "$copy/r4-runs.sh" "$@"
fi
pkg=packages/daemon/cmd/migration-rollback-check
unit=//$pkg:migration-rollback-check_test
main=1c9414dc8a23d32ac67ae7f794fe8916dfbcb4bb
merge21=42ddc7eb254db1618a5cedaf6019d8651cd74165
fix21=2a0fab931fe4e54c03cdb4b19af350b238fb04e5
ctl20=14dd7478937a3f0a28c0d19dc0fdeed2b4d68464
merge20=1145c2108c0bc32031aad917e4915c8e77e8be96
l1=402d4dcca2965d711abb698ca8cbb24d102a960b
l2=2c7846ce202dd628c567c1a04fedf2defcb3bfe3
head20=87bfd6d3dc706e6ae0ae57ddda3a0ade9a77c0db
both=7d4f7e116d8a5d9eba0e1985e221642cd1fb4585
r20733=ae93a47275daaef9e2ed2cca6666583a834659ec
v55=4a91fe9a680d57f76956b2c0bd4a4dc0c4a16790
mutants=$R4_RUNS_COPY/mutants-r4.py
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
for commit in "$main" "$merge21" "$fix21" "$ctl20" "$merge20" "$l1" "$l2" "$head20" "$both" "$r20733" "$v55"; do
  git cat-file -e "$commit^{commit}" || { echo "SCRATCH cannot read commit $commit"; exit 70; }
done
git tag -f legion-v55.1.0 "$v55" >/dev/null || exit 70
echo "SCRATCH head=$scratch parents=$(git rev-parse HEAD^@ | tr '\n' ' ')"
echo "SCRATCH go: $(go version); LEGION_TEST_PG_DSN set: ${LEGION_TEST_PG_DSN:+yes}"

U=TestTheReplayEndsWithTheCountAndNamesOfWhatItDoesNotCover
P=TestComparePublishedReplayRuns
A=TestAFailureOnBothSchemasDropsOnlyTheRunsOwnNoise
T=TestTheReplayGivesThePreviousStoreTestsTheChangeBaseOfThePreviousRelease
# A case list names failed testcases; NAME/* stands for one or more failed subtests of NAME.
RED21="$U
$U/none_off_GitHub_Actions
$U/none_on_GitHub_Actions
$U/one_test_off_GitHub_Actions
$U/one_package_on_GitHub_Actions
$U/a_test,_its_subtest_and_a_package_off_GitHub_Actions
$U/a_test,_its_subtest_and_a_package_on_GitHub_Actions
$U/a_name_with_a_percent_sign_and_a_line_break_on_GitHub_Actions
$P
$P/*
$A
$A/*"
SINGULAR="$U
$U/one_test_off_GitHub_Actions
$U/one_package_on_GitHub_Actions
$U/a_name_with_a_percent_sign_and_a_line_break_on_GitHub_Actions
$P
$P/*
$A
$A/*"
NEW="$T
$T/untouched_schema
$T/candidate-migrated_schema"
MISSING="the first that differs: migration [0-9]+ is missing; the previous release's is 29991230000000_replay_previous_only[.]up[.]sql"
SQLDIFF="the first that differs: migration 0, [0-9]+_[a-z0-9_]+[.]up[.]sql; its SQL differs from the previous release's"
OLDMSG="LoadBase with .* read [0-9]+ migrations, from [^ ]+ to [^ ]+; want the [0-9]+ of the previous release with their statements"
GREEN4=("$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test)

# add NAME COMMIT MUTATION EXIT CASES PRESENT ABSENT TARGET...
# MUTATION is -, a mutant name, or replay-of:COMMIT (the tests of COMMIT with replay.go of that commit).
# PRESENT and ABSENT are extended regular expressions that the failed cases' text must and must not hold ("-" for none).
declare -A want_exit want_cases want_present want_absent targets_of
add() {
  local n=$1
  plan+=("$1|$2|$3")
  want_exit[$n]=$4 want_cases[$n]=$5 want_present[$n]=$6 want_absent[$n]=$7
  shift 7
  targets_of[$n]="$*"
}
add gz_main "$main" - 0 "" - - //:gazelle_test
add u21_red "$fix21" "replay-of:$merge21" 3 "$RED21" - - "$unit"
add u21_green "$fix21" - 0 "" - - "${GREEN4[@]}"
add mu_nosingular "$fix21" mu_nosingular 3 "$SINGULAR" - - "$unit"
add m21073 "$merge21" - 0 "" - - "$unit" //scripts:bun_test_semantic_line_breaks_guides
add m20851_ctl "$ctl20" - 1 "" - - "$unit"
add m20851 "$merge20" - 0 "" - - "$unit"
add load_skip_l1 "$l1" load_skip 0 "" - - "$unit"
add load_skip_l2 "$l2" load_skip 3 "$NEW" "$OLDMSG" "the first that differs" "$unit"
add load_skip_head "$head20" load_skip 3 "$NEW" "$MISSING" "with their statements" "$unit"
add l1_embedded_head "$head20" l1_embedded 3 "$NEW" "$SQLDIFF" "with their statements" "$unit"
add h20851 "$head20" - 0 "" - - "${GREEN4[@]}"
add both "$both" - 0 "" - - "${GREEN4[@]}"
add r20733 "$r20733" - 0 "" - - "$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides

for row in "${plan[@]}"; do
  IFS='|' read -r name commit mutation <<<"$row"
  what=$mutation
  [[ $mutation == - ]] && what="no mutation"
  [[ $mutation != - && $mutation != replay-of:* ]] && what="$mutation: $(python3 -I "$mutants" --describe "$mutation")"
  case ${want_exit[$name]} in
    0) result="exit 0, no failed testcase" ;;
    1) result="exit 1, a build failure, no test.xml" ;;
    3) result="exit 3; failed testcases exactly: $(printf '%s' "${want_cases[$name]}" | tr '\n' ',')" ;;
  esac
  [[ ${want_present[$name]} != - ]] && result+="; the failure text holds /${want_present[$name]}/"
  [[ ${want_absent[$name]} != - ]] && result+=" and not /${want_absent[$name]}/"
  echo "PREDICTION $name (${commit:0:8}, $what; targets ${targets_of[$name]}): $result"
done
L=TestALaunchFromBeforeTheUpgradeIsMarkedAndTheFirstRecordedBranchStands
D=TestADatabaseMainMigratedTakesThisBranchsMigrationsLast
M='does not exist (SQLSTATE 42703)'
echo "PREDICTION replay_fixed (the release runner's daemon_rollback step, GITHUB_ACTIONS=true, previous legion-v55.1.0, candidate $fix21 plus one probe migration with its two tree fences): $L passes once on each schema with no line of its own; no not-covered line for it; one count line in the singular form '1 previous daemon test, subtest or package output ... cover it: <store>/$D' and the same warning; no line in the old wording; no fence_test line about the probe table; step exit 0"
echo "PREDICTION replay_control (previous a stand-in release legion-v900.0.0 that is $fix21 with $(python3 -I "$mutants" --describe mu_launchcontrol), candidate it plus the same probe): $L fails once on each schema, each of its lines '$M'; its not-covered line; one count line in the plural form '2 previous daemon tests, subtests or package outputs ... cover them: <store>/$D, <store>/$L' and the same warning; no fence_test line about the probe table; step exit 0"

cases() {
  PRED=$3 python3 -I - "$1" "$2" "$4" "$5" <<'PY'
import os, re, sys, xml.etree.ElementTree as ET
path, name, present, absent = sys.argv[1:5]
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
for prefix in ("TestTheReplayEndsWithTheCountAndNames", "TestTheReplayGivesThePreviousStoreTests"):
    seen = sorted(c.get("name") for c in cases if c.get("name", "").startswith(prefix))
    print(f"CASES {name} {prefix}*: {len(seen)} lines in test.xml: {seen}")
for g in groups:
    print(f"CASES {name} group {g}* failed: {sum(f.startswith(g) for f in failed)}")
stray = sorted(f for f in failed if f not in exact and not any(f.startswith(g) for g in groups))
missing = sorted(exact - failed)
empty = sorted(g + "*" for g in groups if not any(f.startswith(g) for f in failed))
good = bool(cases) and not stray and not missing and not empty
if not cases:
    print(f"CASES {name} UNKNOWN: test.xml lists no testcase")
for f in stray:
    print(f"CASES {name} MISMATCH failed, not predicted: {f}")
for f in missing + empty:
    print(f"CASES {name} MISMATCH predicted, did not fail: {f}")
if present != "-" or absent != "-":
    text = "\n".join("".join(c.itertext()) + " " + " ".join(e.get("message", "") for e in c) for c in cases if c.get("name") in failed)
    log = os.path.join(os.path.dirname(path), "test.log")
    if os.path.exists(log):
        text += "\n" + open(log, errors="replace").read()
    hits = re.findall(".*(?:" + present + ").*", text) if present != "-" else []
    print(f"MSG {name} lines holding /{present}/: {len(hits)}; first: {hits[:1]}")
    bad = re.findall(".*(?:" + absent + ").*", text) if absent != "-" else []
    print(f"MSG {name} lines holding /{absent}/: {len(bad)}; first: {bad[:1]}")
    ok = (present == "-" or bool(hits)) and not bad
    print(f"MSG {name} {'MATCH' if ok else 'MISMATCH'}")
    good &= ok
print(f"CASES {name} {'MATCH' if good else 'MISMATCH'} the prediction ({len(failed)} failed)")
PY
}

testxml() {
  printf '%s/%s/migration-rollback-check_test/test.xml' "$(bazel info --config=ci bazel-testlogs 2>/dev/null)" "$pkg"
}

declare -A status
verdict=0
for row in "${plan[@]}"; do
  IFS='|' read -r name commit mutation <<<"$row"
  git checkout -q --force --detach "$commit" || { echo "PHASE $name: cannot check out $commit"; status[$name]=UNKNOWN; verdict=1; continue; }
  if [[ $mutation == replay-of:* ]]; then
    git checkout "${mutation#replay-of:}" -- "$pkg/replay.go" || { status[$name]=UNKNOWN; verdict=1; continue; }
  elif [[ $mutation != - ]]; then
    python3 -I "$mutants" . "$mutation" || { status[$name]=UNKNOWN; verdict=1; continue; }
  fi
  read -r -a targets <<<"${targets_of[$name]}"
  rm -f "$(testxml)" "$(dirname "$(testxml)")/test.log"
  echo "PHASE $name begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) dirty=$(git status --porcelain --untracked-files=no | wc -l) targets=${targets[*]}"
  git status --porcelain --untracked-files=no | sed "s/^/PHASE $name changed /"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$commit" "${targets[@]}"
  s=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$s"
  status[$name]=$s
  if [[ ${targets[*]} != *"$unit"* ]]; then
    :
  elif [[ ${want_exit[$name]} == 1 ]]; then
    if [[ -e $(testxml) ]]; then echo "CASES $name MISMATCH a test.xml exists"; else echo "CASES $name MATCH no test.xml, as predicted"; fi
  else
    cases "$(testxml)" "$name" "${want_cases[$name]}" "${want_present[$name]}" "${want_absent[$name]}"
  fi
  if [[ $s == "${want_exit[$name]}" ]]; then echo "EXIT $name MATCH ($s)"; else echo "EXIT $name MISMATCH: $s, predicted ${want_exit[$name]}"; verdict=1; fi
  git checkout -q --force --detach "$commit"
done

# The replays build outside Bazel; the Bazel server's memory goes back to them.
bazel shutdown
echo "SCRATCH bazel shut down $(date -u +%FT%TZ); cgroup max $(cat /sys/fs/cgroup/memory.max 2>/dev/null)"

# replay NAME VERSION CANDIDATE WANT MESSAGE SUMMARY runs the release runner's daemon_rollback step.
replay() {
  local name=$1 version=$2 candidate=$3 want=$4 message=$5 summary=$6 log=$RUNNER_TEMP/replay-$1.log
  git checkout -q --force --detach "$candidate" || { echo "REPLAY $name: cannot check out $candidate"; status[$name]=UNKNOWN; verdict=1; return; }
  echo "REPLAY $name begin $(date -u +%FT%TZ) previous=legion-v$version=$(git rev-parse "legion-v$version^{commit}") candidate=$candidate; new migrations: $(git diff --name-only --no-renames --diff-filter=A "legion-v$version" HEAD -- ':(glob)packages/daemon/internal/store/migrations/*.up.sql' | tr '\n' ' ')"
  GITHUB_ACTIONS=true TMPDIR=$RUNNER_TEMP .github/scripts/release-check-daemon-rollback.sh "$version" "$candidate" '' 2>&1 | tee "$log"
  local s=${PIPESTATUS[0]}
  echo "REPLAY $name end $(date -u +%FT%TZ) exit=$s"
  python3 -I "$R4_RUNS_COPY/replayed-r4.py" "$log" "$name" "$want" "$message" "$summary" "$version"
  status[$name]=$s
  if [[ $s == 0 ]]; then echo "EXIT $name MATCH ($s)"; else echo "EXIT $name MISMATCH: $s, predicted 0"; verdict=1; fi
  git checkout -q --force --detach "$scratch"
}

# probe COMMIT prints a new commit that adds one migration, a table with its two tree fences, to COMMIT.
probe() {
  git checkout -q --force --detach "$1" || return 1
  cat >"$probe_path" <<'SQL'
create table replay_probe_rows (id integer);
create trigger replay_probe_rows_tree_fence after insert or update or delete on replay_probe_rows
    for each row execute function legion_tree_fence('exclusive');
create trigger replay_probe_rows_truncate_fence before truncate on replay_probe_rows
    for each statement execute function legion_tree_fence();
SQL
  git add "$probe_path" && "${g[@]}" commit -q -m "scratch probe migration" && git rev-parse HEAD
}

fixed=$(probe "$fix21") || { echo "SCRATCH cannot make the probe commit on $fix21"; exit 70; }
replay replay_fixed 55.1.0 "$fixed" pass "" "$D"
git checkout -q --force --detach "$fix21" && python3 -I "$mutants" . mu_launchcontrol && "${g[@]}" commit -q -am "scratch stand-in release: mu_launchcontrol" || { echo "SCRATCH cannot make the stand-in release"; exit 70; }
standin=$(git rev-parse HEAD)
git tag -f legion-v900.0.0 "$standin" >/dev/null || exit 70
echo "SCRATCH stand-in release legion-v900.0.0=$standin: $(git diff --stat "$fix21" "$standin" | tail -n 1)"
control=$(probe "$standin") || { echo "SCRATCH cannot make the probe commit on $standin"; exit 70; }
replay replay_control 900.0.0 "$control" fail "$M" "$D,$L"
git checkout -q --force --detach "$scratch"

line=""
for row in "${plan[@]}"; do name=${row%%|*}; line+="$name=${status[$name]} "; done
line+="replay_fixed=${status[replay_fixed]:-UNKNOWN} replay_control=${status[replay_control]:-UNKNOWN}"
echo "VERDICT $line (exits $( ((verdict)) && echo 'differ from' || echo 'match') the predictions; read the CASES, MSG and REPLAYED lines)"
exit "$verdict"
