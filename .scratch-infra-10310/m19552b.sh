#!/usr/bin/env bash
# Scratch only (INFRA-10310). legion #19552's merge of main 0f26f041, d2965185. Phase g: the four
# targets. Each other phase plants one mutant at the merge, the unit test only:
# mres: main's "if settle {" in place of the hand edit "if settle || onlyShadow {" in sql.go;
# mjoin: previousNames' error ends the check again (main.go), as before the merge;
# mctl: main's control of CREATE TABLE IF NOT EXISTS issues loses the merge's "public.".
set -uo pipefail
if [[ -z ${M19552_COPY:-} ]]; then
  copy=$RUNNER_TEMP/m19552b
  mkdir -p "$copy"
  cp .scratch-infra-10310/m19552b.sh "$copy/"
  M19552_COPY=$copy exec bash "$copy/m19552b.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
four=("$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test)
dir=packages/daemon/cmd/migration-rollback-check
head=d2965185fa7529b6a232ff987c022e521687fea4
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
export PATH=$bindir:$PATH
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
echo "SCRATCH head=$(git rev-parse HEAD) parents=$(git log -1 --format=%P)"

TC=TestACheckAfterARefusedStatementTakesTheFindingOfAStatementThatCreatesElsewhere
TE=TestAnErrorReadingThePreviousReleasesFunctionsKeepsTheCandidatesOtherRefusals
TF=TestANewColumnWhoseNameAFunctionWritesWithoutATableNameRefuses
TFC="$TF/control:_CREATE_TABLE_IF_NOT_EXISTS,_with_a_column_of_the_function's_name,_of_a_table_that_the_previous_release_creates"
PRED_g=""
PRED_mres="$TC
$TC/a_serial_column_on_a_table_of_a_role_schema"
PRED_mjoin="$TE"
PRED_mctl="$TF
$TFC"
RES_OLD=$'\t\tif settle || onlyShadow {\n'
RES_NEW=$'\t\t_ = onlyShadow\n\t\tif settle {\n'
JOIN_OLD=$'\texisting, err := previousNames(files)\n\tif err != nil {\n\t\tproblems = append(problems, err)\n\t}\n'
JOIN_NEW=$'\texisting, err := previousNames(files)\n\tif err != nil {\n\t\treturn err\n\t}\n'
CTL_OLD='"create table if not exists public.issues (key text primary key, title text, issue_key text); alter table issues add column note text;"'
CTL_NEW='"create table if not exists issues (key text primary key, title text, issue_key text); alter table issues add column note text;"'
count() { printf '%s\n' "$1" | grep -c .; }
echo "PREDICTION g (#19552 merge $head): exit 0 for the four targets; the unit test lists more than 0 testcases and none failed"
for m in mres mjoin mctl; do
  var=PRED_$m
  echo "PREDICTION $m ($head with mutant $m): unit exit 3; failed testcases exactly these $(count "${!var}"):"
  printf '  %s\n' "${!var}"
done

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
guards = {
    "TestACheckAfterARefusedStatementTakesTheFindingOfAStatementThatCreatesElsewhere": 3,
    "TestAnErrorReadingThePreviousReleasesFunctionsKeepsTheCandidatesOtherRefusals": 1,
}
unknown = []
for test, n in guards.items():
    got = sorted(c.get("name") for c in cases if c.get("name", "") == test or c.get("name", "").startswith(test + "/"))
    print(f"CASES {name} {test} ran {len(got)} testcases (want {n})")
    if len(got) != n:
        unknown.append(f"{test} ran {len(got)} testcases, not {n}")
ctl = "TestANewColumnWhoseNameAFunctionWritesWithoutATableNameRefuses/control:_CREATE_TABLE_IF_NOT_EXISTS,_with_a_column_of_the_function's_name,_of_a_table_that_the_previous_release_creates"
if not any(c.get("name") == ctl for c in cases):
    unknown.append("the control of CREATE TABLE IF NOT EXISTS issues did not run")
if not cases:
    print(f"CASES {name} UNKNOWN: test.xml lists no testcase")
elif unknown:
    for u in unknown:
        print(f"CASES {name} UNKNOWN: {u}")
elif failed == want:
    print(f"CASES {name} MATCH the prediction ({len(want)} failed)")
else:
    for case in sorted(failed - want):
        print(f"CASES {name} MISMATCH failed, not predicted: {case}")
    for case in sorted(want - failed):
        print(f"CASES {name} MISMATCH predicted, did not fail: {case}")
PY
}

mutate() {
  python3 -I - "$@" <<'PY'
import sys
path, old, new = sys.argv[1:4]
text = open(path).read()
if text.count(old) != 1:
    print(f"MUTANT UNKNOWN: {path} holds {text.count(old)} copies of {old!r}")
    raise SystemExit(1)
open(path, "w").write(text.replace(old, new))
print(f"MUTANT applied to {path}: {old!r} -> {new!r}")
PY
}

phase() {
  local name=$1
  shift
  git checkout -q --force --detach "$head" || { echo "PHASE $name: cannot check out $head"; exit 1; }
  local ok=0
  case $name in
  mres) mutate "$dir/sql.go" "$RES_OLD" "$RES_NEW" || ok=1 ;;
  mjoin) mutate "$dir/main.go" "$JOIN_OLD" "$JOIN_NEW" || ok=1 ;;
  mctl) mutate "$dir/rollback_test.go" "$CTL_OLD" "$CTL_NEW" || ok=1 ;;
  esac
  if [[ $ok != 0 ]]; then
    eval "status_$name=UNKNOWN"
    git checkout -q --force --detach "$head"
    return
  fi
  local xml
  xml="$(bazel info bazel-testlogs 2>/dev/null)/$dir/migration-rollback-check_test/test.xml"
  rm -f "$xml"
  echo "PHASE $name begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) parents=$(git log -1 --format=%P) dirty=$(git status --porcelain --untracked-files=no | wc -l)"
  git diff | sed "s/^/PHASE $name diff /"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$head" "$@"
  local status=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$status"
  local var=PRED_$name
  PRED=${!var} cases "$xml" "$name"
  eval "status_$name=$status"
  git checkout -q --force --detach "$head"
}

phase g "${four[@]}"
phase mres "$unit"
phase mjoin "$unit"
phase mctl "$unit"
bazel shutdown
got="$status_g $status_mres $status_mjoin $status_mctl"
want="0 3 3 3"
echo "VERDICT g mres mjoin mctl = $got (want $want; read the CASES lines)"
[[ $got == "$want" ]]
