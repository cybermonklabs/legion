#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/sh/test-lib.sh"

work=$(mktemp -d)
trap 'chmod -R u+w -- "$work"; rm -rf -- "$work"' EXIT
root=$work/candidate
export STUB_LOG=$work/commands RULE_LOG=$work/rules QUERY_LOG=$work/queries TMPDIR="$work/tmp #1"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
unset GITHUB_STEP_SUMMARY
mkdir -p "$root/bazel" "$TMPDIR" "$work/trusted"
cp "$script_dir/check-inventory.sh" "$script_dir/bazel_patterns.py" "$root/bazel/"

mkdir "$work/bin"
export INVENTORY_TIMEOUT_REAL
INVENTORY_TIMEOUT_REAL=$(command -v timeout)
export TIMEOUT_LOG=$work/timeouts
cat > "$work/bin/timeout" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$TIMEOUT_LOG"
exec "$INVENTORY_TIMEOUT_REAL" "$@"
STUB
chmod +x "$work/bin/timeout"
export PATH="$work/bin:$PATH"

echo "case: apostrophes in the candidate's exclusion reasons"
reader=$work/read-exclusions.sh
sed '/^scratch=/,$d' "$script_dir/test-inventory.sh" > "$reader"
expected=$(awk '/^[[:alnum:]_.-]+\// {print $1}' "$reader")
[[ -n $expected ]]
printf '%s\n' 'printf "%s\n" "${excluded_patterns[@]}"' >> "$reader"
patterns=$(bash "$reader")
check "the candidate reads every exclusion in order" "$(is "$patterns" "$expected")"
sed -E "s|^([[:alnum:]_.-]+/[^[:space:]]+) .*|\\1 the runner's release check's inputs|" "$reader" > "$reader.quoted"
patterns=$(bash "$reader.quoted")
check "punctuation in a reason cannot change the patterns" "$(is "$patterns" "$expected")"

cat > "$work/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
cache=shared command= format= query_file= output_base= persistent=false
for arg in "$@"; do
  case $arg in
    --bazelrc=*)
      cache=$(python3 -c 'import shlex, sys
print(shlex.split(open(sys.argv[1]).read(), comments=True)[1].removeprefix("--repo_contents_cache="))' "${arg#*=}")
      ;;
    --repo_contents_cache=*) cache=${arg#*=} ;;
    --output_base=*) output_base=${arg#*=} ;;
    --max_idle_secs=60) persistent=true ;;
    --output=*) format=${arg#*=} ;;
    --query_file=*) query_file=${arg#*=} ;;
    -*) ;;
    *) command=${command:-$arg} ;;
  esac
done
printf '%s\t%s\t%s\n' "${PWD##*/}" "$command" "$cache" >> "$STUB_LOG"
if [[ $cache != shared && ! -d $cache ]]; then
  mkdir -p "$cache/repository/read-only"
  touch "$cache/repository/read-only/file"
  chmod a-w "$cache/repository/read-only"
fi
if [[ $command == query ]]; then
  [[ $format == streamed_jsonproto && $(<"$query_file") == '//...' ]]
  read -r _ version < bazel/query-input.py
  if [[ ${PWD##*/} == tree ]]; then
    [[ ! -e .inventory-query-marker ]]
    : > .inventory-query-marker
  fi
  printf '%s\t%s\t%s\t%s\t%s\n' "$PWD" "$version" "$cache" "$output_base" "$persistent" >> "$QUERY_LOG"
  printf '{"type":"RULE","rule":{"name":"//a:%s_test","ruleClass":"sh_test"}}\n' "$version"
elif [[ $command == info && ${!#} == output_base ]]; then
  mkdir -p "$output_base"
  printf '%s\n' "$output_base"
fi
STUB
chmod +x "$work/bazel"

cat > "$work/inventory-bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
if (( $# == 2 )) && [[ ( $1 == build && $2 == //bazel/bun:typescript ) || ( $1 == info && $2 == bazel-bin ) ]]; then
  cd "$GITHUB_WORKSPACE"
  exec "$LEGION_TARGET_BAZEL" "$@"
fi
exec "$LEGION_INVENTORY_BAZEL" "$@"
STUB
chmod +x "$work/inventory-bazel"

printf '# base\n' > "$root/bazel/query-input.py"
cat > "$root/bazel/test-inventory.sh" <<'INVENTORY'
#!/usr/bin/env bash
set -euo pipefail
[[ $# == 2 && $1 == --rules && -s $2 ]]
query_file=$(mktemp)
printf '//...\n' > "$query_file"
"$BAZEL" --batch --output_base="$query_file-output" query --output=streamed_jsonproto "--query_file=$query_file" >/dev/null
"$BAZEL" build //bazel/bun:typescript
"$BAZEL" info bazel-bin
: > "$LEGION_INVENTORY_FINDINGS"
echo "test inventory: complete"
INVENTORY
git -C "$root" init -q
git -C "$root" config user.email test@example.com
git -C "$root" config user.name test
git -C "$root" add -A
git -C "$root" commit -q -m "base without saved comparison graph support"
old_base=$(git -C "$root" rev-parse HEAD)

cat > "$root/bazel/test-inventory.sh" <<'INVENTORY'
#!/usr/bin/env bash
set -euo pipefail
[[ $# == 2 && $1 == --rules ]]
echo '::error::both trees have this finding'
echo "test inventory: complete"
exit 1
INVENTORY
git -C "$root" commit -q -am "base without finding records"
annotation_base=$(git -C "$root" rev-parse HEAD)

cat > "$root/bazel/test-inventory.sh" <<'INVENTORY'
#!/usr/bin/env bash
set -euo pipefail
[[ $# == 2 && $1 == --rules ]]
{
  echo '{"file":"","message":"both trees have this finding"}'
  if grep -qF '//a:candidate_test' "$2"; then
    echo '{"file":"bazel/query-input.py","message":"only the candidate has this finding"}'
  fi
} > "$LEGION_INVENTORY_FINDINGS"
echo "test inventory: complete"
exit 1
INVENTORY
git -C "$root" commit -q -am "base with a finding in the candidate alone"
finding_base=$(git -C "$root" rev-parse HEAD)

cat > "$root/bazel/test-inventory.sh" <<'INVENTORY'
#!/usr/bin/env bash
set -euo pipefail
rules= base_rules=
while (( $# )); do
  case $1 in
    --rules) rules=$2 ;;
    --base-rules) base_rules=$2 ;;
    *) exit 2 ;;
  esac
  shift 2
done
python3 - "$rules" "$base_rules" >> "$RULE_LOG" <<'PY'
import json
import sys
from pathlib import Path

def label(path):
    return json.loads(Path(path).read_text())["rule"]["name"]

sys.stdout.write("\t".join([Path.cwd().name, label(sys.argv[1]), label(sys.argv[2])]) + "\n")
PY
"$BAZEL" build //bazel/bun:typescript
"$BAZEL" info bazel-bin
printf '{"file":"","message":"%s build //bazel/bun:typescript failed"}\n' "$BAZEL" > "$LEGION_INVENTORY_FINDINGS"
if [[ -v GITHUB_STEP_SUMMARY ]]; then
  printf 'base checker on %s\n' "${PWD##*/}" >> "$GITHUB_STEP_SUMMARY"
fi
echo "test inventory: complete"
exit 1
INVENTORY

git -C "$root" commit -q -am "base with saved comparison graph support"
base=$(git -C "$root" rev-parse HEAD)

cat > "$root/bazel/test-inventory.sh" <<'INVENTORY'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$#" > "$RULE_LOG.count"
if [[ ${EDIT_DURING_INVENTORY:-} == yes ]]; then
  printf 'changed\n' >> bazel/query-input.py
fi
if [[ -v EXPECT_BUN_ARTIFACT ]]; then
  [[ $LEGION_BUN_RECEIPTS == "$EXPECT_BUN_ARTIFACT" && $LEGION_BUN_RECEIPT_SIDE == head &&
     $LEGION_BUN_RECEIPT_PACKAGES == "$EXPECT_BUN_ARTIFACT/packages.json" &&
     $* == "--rules $EXPECT_BUN_ARTIFACT/head.rules --base-rules $EXPECT_BUN_ARTIFACT/base.rules" ]]
else
  [[ ! -v LEGION_BUN_RECEIPTS && ! -v LEGION_BUN_RECEIPT_SIDE && ! -v LEGION_BUN_RECEIPT_PACKAGES ]]
fi
if [[ ${EXPECT_LIVE_INVENTORY:-} == yes && ${PWD##*/} == candidate && ${1:-} != --rules ]]; then
  query_file=$(mktemp)
  printf '//...\n' > "$query_file"
  "$BAZEL" query --output=streamed_jsonproto "--query_file=$query_file" >/dev/null
fi
"$BAZEL" build //a:tool
if [[ -v GITHUB_STEP_SUMMARY ]]; then
  printf 'candidate checker on %s\n' "${PWD##*/}" >> "$GITHUB_STEP_SUMMARY"
fi
if [[ $(<bazel/query-input.py) != "${EXPECTED_CANDIDATE_SOURCE:-# candidate}" ]]; then
  printf '%s\n' '{"file":"bazel/query-input.py","message":"the checker read dirty source bytes"}' > "$LEGION_INVENTORY_FINDINGS"
  echo "test inventory: complete"
  exit 1
fi
: > "$LEGION_INVENTORY_FINDINGS"
echo "test inventory: complete"
INVENTORY
mkdir -p "$root/bazel/casecap" "$root/bazel/bun"
cp "$script_dir/casecap/"{capture_bun_registrations.py,registrations.py} "$root/bazel/casecap/"
cp "$script_dir/bun/"{registration-mode.sh,registrations.ts} "$root/bazel/bun/"
printf '# candidate\n' > "$root/bazel/query-input.py"
git -C "$root" add -- bazel/casecap bazel/bun
git -C "$root" commit -q -am "change the checker"

: > "$STUB_LOG"
: > "$RULE_LOG"
: > "$QUERY_LOG"
printf '# dirty\n' > "$root/bazel/query-input.py"
step_summary=$work/step-summary.md
: > "$step_summary"
status=0
output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
  LEGION_BUN_RECEIPTS=stale LEGION_BUN_RECEIPT_SIDE=head LEGION_BUN_RECEIPT_PACKAGES=stale \
  GITHUB_STEP_SUMMARY="$step_summary" bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?

commands() { awk -F '\t' -v tree="$1" '$1 == tree && $2 != "clean" { print $2 }' "$STUB_LOG" | LC_ALL=C sort | paste -sd ' ' -; }
caches() { awk -F '\t' -v tree="$1" '$1 == tree && $2 != "clean" { print $3 }' "$STUB_LOG" | LC_ALL=C sort -u; }
scratch_cache() { [[ $1 == "$TMPDIR/"* ]] && echo true || echo false; }

echo "case: a change to a checker file"
check "the committed candidate gets both saved graphs" "$(is "$(<"$RULE_LOG.count")" 4)"
check "the base checker uses the saved graph without querying again" "$(is "$(commands base-tree)" "build info")"
check "the candidate checker uses a detached tree without querying again" "$(is "$(commands candidate-tree)" build)"
check "the trusted head checker uses the saved graph without querying again" "$(is "$(commands head-tree)" "build info")"
check "the graph preparation queries once per exact snapshot and never runs tests" \
  "$(is "$(commands tree)" "info query query shutdown")"
check "the queries read the base and the candidate in order" "$(is "$(cut -f2 "$QUERY_LOG" | paste -sd ' ' -)" "base candidate")"
check "both queries use the same checkout and server startup" "$(is "$(cut -f1,4,5 "$QUERY_LOG" | sort -u | wc -l)" 1)"
check "both queries use a persistent Bazel server" "$(is "$(cut -f5 "$QUERY_LOG" | sort -u)" true)"
check "both replays read the committed graphs for their own tree and the comparison base" \
  "$(is "$(LC_ALL=C sort "$RULE_LOG")" $'base-tree\t//a:base_test\t//a:base_test\nhead-tree\t//a:candidate_test\t//a:base_test')"
check "the base tree's contents cache is in scratch" "$(scratch_cache "$(caches base-tree)")"
check "the base tree names no second contents cache" "$(is "$(caches base-tree | wc -l)" 1)"
check "the candidate checker names the shared contents cache" "$(is "$(caches candidate-tree)" shared)"
check "the candidate query uses the shared contents cache" "$(is "$(awk -F '\t' '$2 == "candidate" { print $3 }' "$QUERY_LOG")" shared)"
check "the base query uses a contents cache in scratch" "$(scratch_cache "$(awk -F '\t' '$2 == "base" { print $3 }' "$QUERY_LOG")")"
check "a finding that names Bazel is the same finding in both trees" "$(is "$status" 0)"
check "the candidate checker accepts the committed source despite the dirty checkout" "$(is "$status" 0)"
check "a source-only run reports the absent native evidence once" \
  "$(is "$(grep -c '^Bun runtime registration comparison did not run\.' <<< "$output" || true)" 1)"
check "the dirty checkout itself was left intact" "$(is "$(<"$root/bazel/query-input.py")" '# dirty')"
check "the base tree's contents cache is deleted" "$(is "$(ls -A "$TMPDIR")" "")"
check "only the candidate checker writes the step summary, once" \
  "$(is "$(<"$step_summary")" 'candidate checker on candidate-tree')"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"
printf '# candidate\n' > "$root/bazel/query-input.py"

warm_rules=$work/warm-base.rules
printf '%s\n' '{"type":"RULE","rule":{"name":"//a:base_test","ruleClass":"sh_test"}}' > "$warm_rules"
run_live_inventory() {
  local comparison=$1
  env -u LEGION_TARGET_BAZEL -u LEGION_BUN_WORKFLOW_ARTIFACT \
    BAZEL="$work/bazel" LEGION_INVENTORY_BAZEL="$work/bazel" LEGION_BASE_SHA="$comparison" \
    EXPECT_LIVE_INVENTORY=yes bash -c 'cd -- "$1" && exec bash bazel/check-inventory.sh --base-rules "$2"' \
    inventory "$root" "${2:-$warm_rules}"
}

echo "case: both live workflows pass the captured base graph unchanged"
: > "$QUERY_LOG"
: > "$STUB_LOG"
: > "$RULE_LOG"
: > "$TIMEOUT_LOG"
status=0
output=$(run_live_inventory "$base" 2>&1) || status=$?
check "the warm route accepts the absolute graph" "$(is "$status" 0)"
check "the warm route queries just the exact candidate snapshot" \
  "$(is "$(cut -f2 "$QUERY_LOG")" candidate)"
check "the live checkout uses both graphs without querying again" "$(is "$(commands candidate)" build)"
check "the clean live checkout gets both saved graphs" "$(is "$(<"$RULE_LOG.count")" 4)"
check "the trusted replays used the warm base graph" \
  "$(is "$(LC_ALL=C sort "$RULE_LOG")" $'base-tree\t//a:base_test\t//a:base_test\nhead-tree\t//a:candidate_test\t//a:base_test')"
check "every warm replay lets the workflow own its process group" \
  "$(is "$(grep -c -E '^--kill-after=10s --foreground 360 bash bazel/test-inventory.sh' "$TIMEOUT_LOG" || true)" 3)"
check "the supplied base graph remains available to the workflow" "$(contains "$(<"$warm_rules")" '//a:base_test')"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: warm mode with an unchanged checker queries the candidate and uses the saved base"
: > "$QUERY_LOG"
: > "$TIMEOUT_LOG"
sed 's|//a:base_test|//a:candidate_test|' "$warm_rules" > "$work/warm-head.rules"
status=0
output=$(run_live_inventory "$(git -C "$root" rev-parse HEAD)" "$work/warm-head.rules" 2>&1) || status=$?
check "the unchanged checker accepts the live invocation" "$(is "$status" 0)"
check "only the live candidate is queried" "$(is "$(cut -f1 "$QUERY_LOG")" "$root")"
check "the unchanged checker gets only the saved base graph" "$(is "$(<"$RULE_LOG.count")" 2)"
check "the unchanged checker also runs in the workflow process group" \
  "$(is "$(grep -c -E '^--kill-after=10s --foreground 360 bash bazel/test-inventory.sh' "$TIMEOUT_LOG" || true)" 1)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: an ignored source changes the candidate graph"
printf '*.LOCAL.*\n' >> "$root/.git/info/exclude"
touch "$root/extra.LOCAL.foo_test.go"
: > "$QUERY_LOG"
status=0
output=$(run_live_inventory "$base" 2>&1) || status=$?
check "Git status ignores the extra source" "$(is "$(git -C "$root" status --porcelain)" '')"
check "the ignored source prevents graph reuse" "$(is "$(<"$RULE_LOG.count")" 0)"
check "the ignored source causes a new working-tree query" \
  "$(is "$(grep -c -F "$root"$'\t' "$QUERY_LOG" || true)" 1)"
check "the fresh candidate query succeeds" "$(is "$status" 0)"
rm "$root/extra.LOCAL.foo_test.go"

echo "case: an edit during the candidate inventory invalidates the saved graph"
status=0
output=$(EDIT_DURING_INVENTORY=yes EXPECTED_CANDIDATE_SOURCE=$'# candidate\nchanged' \
  run_live_inventory "$base" 2>&1) || status=$?
check "the candidate started with both saved graphs" "$(is "$(<"$RULE_LOG.count")" 4)"
check "the checker refuses the stale result" "$(is "$status" 1)"
check "the checker explains the change" "$(is "$(grep -c 'candidate changed during inventory' <<< "$output" || true)" 1)"
printf '# candidate\n' > "$root/bazel/query-input.py"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: the working tree no longer matches the captured candidate"
printf '# dirty\n' > "$root/bazel/query-input.py"
: > "$RULE_LOG"
: > "$RULE_LOG.count"
status=0
output=$(EXPECTED_CANDIDATE_SOURCE='# dirty' run_live_inventory "$base" 2>&1) || status=$?
check "the dirty candidate runs without saved graphs" "$(is "$(<"$RULE_LOG.count")" 0)"
check "the committed replays still use the captured candidate and comparison base" \
  "$(is "$(LC_ALL=C sort "$RULE_LOG")" $'base-tree\t//a:base_test\t//a:base_test\nhead-tree\t//a:candidate_test\t//a:base_test')"
check "checking the working tree still succeeds" "$(is "$status" 0)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"
printf '# candidate\n' > "$root/bazel/query-input.py"

echo "case: relative base graph operands are a usage error"
status=0
output=$(cd "$work" && bash "$root/bazel/check-inventory.sh" --base-rules warm-base.rules 2>&1) || status=$?
check "the relative base graph is refused as usage" "$(is "$status" 2)"
check "the usage names both accepted options" "$(contains "$output" '--base-rules ABSOLUTE_FILE | --bun-artifact DIRECTORY')"

echo "case: an older base's checker uses the trusted compiler and queries its own comparison graph"
: > "$STUB_LOG"
status=0
output=$(GITHUB_WORKSPACE="$work/trusted" LEGION_TARGET_BAZEL="$work/bazel" \
  LEGION_INVENTORY_BAZEL="$work/bazel" BAZEL="$work/inventory-bazel" LEGION_BASE_SHA="$old_base" \
  bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
check "both replays build and find the compiler in the trusted checkout" "$(is "$(commands trusted)" "build build info info")"
check "the graph preparation queries both snapshots once with their launchers" \
  "$(is "$(commands tree)" "info info query query shutdown")"
check "the older checker still performs its own comparison query" "$(is "$(commands base-tree)" query)"
check "the comparison queries use a contents cache in scratch" "$(scratch_cache "$(caches base-tree)")"
check "the comparison queries do not also use the shared cache" "$(is "$(caches base-tree | wc -l)" 1)"
check "the candidate checker runs in its detached tree" "$(is "$(commands candidate-tree)" build)"
check "the check completes without new findings" "$(is "$status" 0)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: the base's checker finds a fault in the candidate alone"
status=0
output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$finding_base" \
  bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
check "the finding only in the candidate is new, and the finding in both trees is not" \
  "$(is "$(grep '^::error::' <<< "$output")" \
    "::error::The checker of the change base ($finding_base) finds in this tree: bazel/query-input.py: only the candidate has this finding")"
check "the new finding fails the check" "$(is "$status" 1)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: an older base's checker writes no finding records"
status=0
output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$annotation_base" \
  bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
check "the check names the base whose inventory writes no records" "$(contains "$output" \
  "::error::The checker of the change base: the inventory of $annotation_base writes no finding records; comparison UNKNOWN.")"
check "no inventory runs" "$(is "$(grep -c '^::group::Test inventory on' <<< "$output" || true)" 0)"
check "the check fails" "$(is "$status" 1)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: the workflow requires an artifact and none was downloaded"
: > "$QUERY_LOG"
status=0
output=$(env -u LEGION_BUN_WORKFLOW_ARTIFACT LEGION_BUN_REQUIRE_ARTIFACT=1 \
  BAZEL="$work/bazel" LEGION_BASE_SHA="$base" bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
check "missing required evidence fails with its own reason" "$(contains "$output" 'the required workflow capture artifact is missing')"
check "missing required evidence stops before any graph query" "$(is "$(<"$QUERY_LOG")" '')"
check "missing required evidence fails the check" "$(is "$status" 1)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: workflow mode consumes its verified graphs and supplies the verified receipt directory"
export GITHUB_REPOSITORY=example/fixture GITHUB_RUN_ID=123456 GITHUB_RUN_ATTEMPT=1
artifact=$work/artifact
head=$(git -C "$root" rev-parse HEAD)
(cd "$root" && env -u GITHUB_ACTIONS -u LEGION_TARGET_BAZEL BAZEL="$work/bazel" \
  python3 -I bazel/casecap/capture_bun_registrations.py --base "$base" --head "$head" \
  --workflow-artifact --out "$artifact")
: > "$QUERY_LOG"
status=0
output=$(env -u GITHUB_ACTIONS -u LEGION_TARGET_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
  LEGION_BUN_REQUIRE_ARTIFACT=1 LEGION_BUN_WORKFLOW_ARTIFACT="$artifact" EXPECT_BUN_ARTIFACT="$artifact" \
  bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
check "the consumer verifies the producer's artifact" "$(contains "$output" 'verified the workflow capture artifact')"
check "the consumer does not re-query the graphs" "$(is "$(<"$QUERY_LOG")" '')"
check "the verified artifact replays successfully" "$(is "$status" 0)"
check "artifact replay does not report source-only coverage" \
  "$(is "$(grep -c '^Bun runtime registration comparison did not run\.' <<< "$output" || true)" 0)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: the explicit artifact argument resolves relative to the caller"
: > "$QUERY_LOG"
status=0
output=$(cd "$work" && env -u GITHUB_ACTIONS -u LEGION_TARGET_BAZEL \
  BAZEL="$work/bazel" LEGION_BASE_SHA="$base" LEGION_BUN_REQUIRE_ARTIFACT=1 \
  LEGION_BUN_WORKFLOW_ARTIFACT=stale EXPECT_BUN_ARTIFACT="$artifact" \
  bash "$root/bazel/check-inventory.sh" --bun-artifact artifact 2>&1) || status=$?
check "the explicit artifact replaces the environment default" "$(is "$status" 0)"
check "the explicit artifact also avoids graph queries" "$(is "$(<"$QUERY_LOG")" '')"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: workflow mode refuses stale evidence"
status=0
output=$(env -u GITHUB_ACTIONS -u LEGION_TARGET_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
  GITHUB_RUN_ATTEMPT=2 LEGION_BUN_REQUIRE_ARTIFACT=1 LEGION_BUN_WORKFLOW_ARTIFACT="$artifact" \
  bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
check "the consumer rejects a different workflow attempt" "$(contains "$output" 'different workflow run or attempt')"
check "stale evidence stops before any inventory replay" "$(is "$(grep -c '^::group::Test inventory on' <<< "$output" || true)" 0)"
check "stale evidence fails the check" "$(is "$status" 1)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: the action-budget mode requires evidence even without the workflow flag"
status=0
output=$(env -u LEGION_BUN_WORKFLOW_ARTIFACT -u LEGION_BUN_REQUIRE_ARTIFACT BAZEL="$work/bazel" \
  LEGION_BASE_SHA="$base" bash "$root/bazel/check-inventory.sh" --bun-action-budgets 2>&1) || status=$?
check "the action check gives a missing-evidence finding" "$(contains "$output" 'the required workflow capture artifact is missing')"
check "missing evidence fails the action check" "$(is "$status" 1)"
check "the missing-evidence action check makes no query" "$(is "$(<"$QUERY_LOG")" '')"

cat > "$root/bazel/casecap/bun_action_timeouts.py" <<'PY'
import os
import sys
from pathlib import Path

artifact = Path(os.environ["EXPECT_BUN_ARTIFACT"])
assert os.environ["LEGION_BUN_RECEIPTS"] == str(artifact)
assert os.environ["LEGION_BUN_RECEIPT_SIDE"] == "head"
assert os.environ["LEGION_BUN_RECEIPT_PACKAGES"] == str(artifact / "packages.json")
assert sys.argv[1:] == ["--rules", str(artifact / "head.rules"), "--base-rules", str(artifact / "base.rules")]
Path(os.environ["LEGION_INVENTORY_FINDINGS"]).touch()
print("action comparison received the two saved graphs")
print("test inventory: complete")
PY
git -C "$root" add -- bazel/casecap/bun_action_timeouts.py
git -C "$root" commit -q -m "adopt the action comparison"
base=$(git -C "$root" rev-parse HEAD)
printf 'input\n' > "$root/notes.txt"
git -C "$root" add -- notes.txt
git -C "$root" commit -q -m "change a non-checker input"
head=$(git -C "$root" rev-parse HEAD)
artifact=$work/action-artifact
(cd "$root" && env -u GITHUB_ACTIONS -u LEGION_TARGET_BAZEL BAZEL="$work/bazel" \
  python3 -I bazel/casecap/capture_bun_registrations.py --base "$base" --head "$head" \
  --workflow-artifact --out "$artifact")
: > "$QUERY_LOG"
status=0
output=$(env -u GITHUB_ACTIONS -u LEGION_TARGET_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
  EXPECT_BUN_ARTIFACT="$artifact" bash "$root/bazel/check-inventory.sh" --bun-action-budgets \
  --bun-artifact "$artifact" 2>&1) || status=$?
check "the verified action check passes" "$(is "$status" 0)"
check "the action check uses the saved rule graphs" "$(contains "$output" 'action comparison received the two saved graphs')"
check "the verified action check makes no query" "$(is "$(<"$QUERY_LOG")" '')"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

summary "check-inventory.sh"
