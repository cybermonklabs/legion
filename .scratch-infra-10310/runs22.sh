#!/usr/bin/env bash
# Scratch only (INFRA-10310). legion #22203 at 802b9202, the test of a DROP of the migration's
# temporary table beside a public table. Phase g: the four targets. Phase mb5: Tester19552's fault B5,
# ownTemporary marks changes[i*0] for each own object of a DROP, the unit test only.
set -uo pipefail
if [[ -z ${RUNS22_COPY:-} ]]; then
  copy=$RUNNER_TEMP/runs22
  mkdir -p "$copy"
  cp .scratch-infra-10310/runs22.sh "$copy/"
  RUNS22_COPY=$copy exec bash "$copy/runs22.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
four=("$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test)
dir=packages/daemon/cmd/migration-rollback-check
head=802b9202913395f179617e2b5781d6eb90da68c4
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
export PATH=$bindir:$PATH
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
echo "SCRATCH head=$(git rev-parse HEAD) parents=$(git log -1 --format=%P)"

TB=TestADropOfTheMigrationsTemporaryTableBesideAPublicTableRefusesForThePublicTableAlone
TOWN=TestADropOrRenameOfTheMigrationsOwnTemporaryRelationPasses
PRED_g=""
PRED_mb5="$TB
$TB/drop_table_claims,_scratch;"
GUARD="$TB=3 $TOWN=12"
B5_OLD=$'\t\t\tif own(schema, name) {\n\t\t\t\tmark(&changes[i])\n'
B5_NEW=$'\t\t\tif own(schema, name) {\n\t\t\t\tmark(&changes[i*0])\n'
count() { printf '%s\n' "$1" | grep -c .; }
echo "PREDICTION g (#22203 at $head): exit 0 for the four targets; no failed testcase"
echo "PREDICTION mb5 ($head with fault B5): unit exit 3; failed testcases exactly these $(count "$PRED_mb5"):"
printf '  %s\n' "$PRED_mb5"

cases() {
  python3 -I - "$1" "$2" "$3" <<'PY'
import os, sys, xml.etree.ElementTree as ET
path, name, guard = sys.argv[1], sys.argv[2], sys.argv[3]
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
off = {}
for item in guard.split():
    test, expected = item.rsplit("=", 1)
    got = [c.get("name") for c in cases if c.get("name", "") == test or c.get("name", "").startswith(test + "/")]
    print(f"CASES {name} {test} ran {len(got)} testcases (want {expected}): {sorted(got) if len(got) < 4 else ''}")
    if len(got) != int(expected):
        off[test] = len(got)
if not cases:
    print(f"CASES {name} UNKNOWN: test.xml lists no testcase")
elif off:
    print(f"CASES {name} UNKNOWN: a guarded test ran another count of testcases: {off}")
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
  mb5) mutate "$dir/sql.go" "$B5_OLD" "$B5_NEW" || ok=1 ;;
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
  PRED=${!var} cases "$xml" "$name" "$GUARD"
  eval "status_$name=$status"
  git checkout -q --force --detach "$head"
}

phase g "${four[@]}"
phase mb5 "$unit"
bazel shutdown
got="$status_g $status_mb5"
want="0 3"
echo "VERDICT g mb5 = $got (want $want; read the CASES lines)"
[[ $got == "$want" ]]
