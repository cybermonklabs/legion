#!/usr/bin/env bash
# Scratch only (INFRA-10310, #20851 round 2): red and green for each review finding, the mutants, the
# final head on four targets, and builds of the head merged with #20733 and with #21073. The script
# copies itself out of the tree first, because it checks out other commits.
set -uo pipefail
if [[ -z ${R2_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/r2-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/r2-runs.sh .scratch-infra-10310/mutants-r2.py "$copy/"
  R2_RUNS_COPY=$copy exec bash "$copy/r2-runs.sh" "$@"
fi
pkg=packages/daemon/cmd/migration-rollback-check
unit=//$pkg:migration-rollback-check_test
merge=0d478190ed68ddf9731dc528b35725fd87e4f7ec
m1=eec962e99a2c0697f045d60063b595ba0b568f73
l1=89a789af372fe82d322b1420c58aae76f14d55f5
l2=724fb87d72369479bb881c7240f143947ddd84db
head=d50ad758461a641eecec0ea139a37fc85f6679cf
m20733=f6a73380bf92302cca6e437bcf10c783ada60b8d
m21073=2bfd950b1159322a2e7e8ec396d125d3b9032393
mutants=$R2_RUNS_COPY/mutants-r2.py
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
scratch=$(git rev-parse HEAD)
for commit in "$merge" "$m1" "$l1" "$l2" "$head" "$m20733" "$m21073"; do
  git cat-file -e "$commit^{commit}" || { echo "SCRATCH cannot read commit $commit"; exit 70; }
done
echo "SCRATCH head=$scratch parents=$(git rev-parse HEAD^@ | tr '\n' ' ')"
echo "SCRATCH go: $(go version)"

T=TestTheReplayGivesThePreviousStoreTestsTheChangeBaseOfThePreviousRelease
OLD="$T
$T/LoadBase_reads_the_previous_release's_migrations"
NEW="$T
$T/untouched_schema
$T/candidate-migrated_schema"
# phase NAME COMMIT MUTATION PREDICTED-EXIT PREDICTED-FAILED-CASES TARGET...
# MUTATION is -, a mutant name, or replay-of:COMMIT (the tests of COMMIT with replay.go of that commit).
declare -A want_exit want_cases
plan=()
add() { plan+=("$1|$2|$3"); want_exit[$1]=$4; want_cases[$1]=$5; }
add h1red "$merge" h1_sevenargs 1 ""
add h1green "$merge" - 0 ""
add m1_nocall_old "$merge" m1_nocall_old 0 ""
add m1_candidate_old "$merge" m1_candidate_old 0 ""
add m1red "$m1" "replay-of:$merge" 1 ""
add m1green "$m1" - 0 ""
add m1_nocall_m1 "$m1" m1_nocall 3 "$OLD"
add m1_head_m1 "$m1" m1_head 3 "$OLD"
add l1_embedded_m1 "$m1" l1_embedded 0 ""
add l1_embedded_l1 "$l1" l1_embedded 3 "$OLD"
add l2_absolute_l1 "$l1" l2_absolute 0 ""
add l2_absolute_l2 "$l2" l2_absolute 3 "$NEW"
add green "$head" - 0 ""
add m1_nocall_head "$head" m1_nocall 3 "$NEW"
add m1_head_head "$head" m1_head 3 "$NEW"
add l1_embedded_head "$head" l1_embedded 3 "$NEW"
add l2_absolute_head "$head" l2_absolute 3 "$NEW"
add merge20733 "$m20733" - 0 ""
add merge21073 "$m21073" - 0 ""
for row in "${plan[@]}"; do
  IFS='|' read -r name commit mutation <<<"$row"
  what=$mutation
  [[ $mutation == - ]] && what="no mutation"
  [[ $mutation != - && $mutation != replay-of:* ]] && what="$mutation: $(python3 -I "$mutants" --describe "$mutation")"
  case ${want_exit[$name]} in
    0) result="exit 0, no failed testcase" ;;
    1) result="exit 1, a build failure, no test.xml" ;;
    3) result="exit 3; failed testcases exactly: $(printf '%s' "${want_cases[$name]}" | tr '\n' ',' )" ;;
  esac
  echo "PREDICTION $name (${commit:0:8}, $what): $result"
done
echo "PREDICTION green also runs //:release_check_daemon_rollback_test, //scripts:bun_test_semantic_line_breaks_guides and //:gazelle_test, each passing; merge20733 and merge21073 also run //:release_check_daemon_rollback_test, passing"

cases() {
  PRED=$3 python3 -I - "$1" "$2" <<'PY'
import os, sys, xml.etree.ElementTree as ET
path, name = sys.argv[1], sys.argv[2]
pred = {p for p in os.environ.get("PRED", "").split("\n") if p}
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
target = [c.get("name") for c in cases if c.get("name", "").startswith("TestTheReplayGivesThePreviousStoreTests")]
print(f"CASES {name} the change-base test has {len(target)} lines in test.xml: {sorted(target)}")
if not cases:
    print(f"CASES {name} UNKNOWN: test.xml lists no testcase")
elif failed == pred:
    print(f"CASES {name} MATCH the prediction ({len(failed)} failed)")
else:
    for f in sorted(failed - pred):
        print(f"CASES {name} MISMATCH failed, not predicted: {f}")
    for f in sorted(pred - failed):
        print(f"CASES {name} MISMATCH predicted, did not fail: {f}")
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
  targets=("$unit")
  [[ $name == green ]] && targets+=(//:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test)
  [[ $name == merge20733 || $name == merge21073 ]] && targets+=(//:release_check_daemon_rollback_test)
  rm -f "$(testxml)"
  echo "PHASE $name begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) dirty=$(git status --porcelain --untracked-files=no | wc -l) targets=${targets[*]}"
  git status --porcelain --untracked-files=no | sed "s/^/PHASE $name changed /"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$commit" "${targets[@]}"
  s=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$s"
  status[$name]=$s
  if [[ ${want_exit[$name]} == 1 ]]; then
    if [[ -e $(testxml) ]]; then echo "CASES $name a test.xml exists"; else echo "CASES $name no test.xml, as predicted"; fi
  else
    cases "$(testxml)" "$name" "${want_cases[$name]}"
  fi
  if [[ $s == "${want_exit[$name]}" ]]; then echo "EXIT $name MATCH ($s)"; else echo "EXIT $name MISMATCH: $s, predicted ${want_exit[$name]}"; verdict=1; fi
  git checkout -q --force --detach "$commit"
done
git checkout -q --force --detach "$scratch"
line=""
for row in "${plan[@]}"; do name=${row%%|*}; line+="$name=${status[$name]} "; done
echo "VERDICT $line(exits $( ((verdict)) && echo 'differ from' || echo 'match') the predictions; read the CASES lines)"
exit "$verdict"
