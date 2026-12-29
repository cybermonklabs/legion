#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/sh/test-lib.sh"

work=$(mktemp -d)
trap 'chmod -R u+w -- "$work"; rm -rf -- "$work"' EXIT
root=$work/candidate
export STUB_LOG=$work/commands RULE_LOG=$work/rules TMPDIR="$work/tmp #1"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
mkdir -p "$root/bazel" "$TMPDIR" "$work/trusted"
cp "$script_dir/"{check-inventory.sh,bazel_patterns.py,size_ratchet.py,ratchet_moves.py} "$root/bazel/"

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
cache=shared command= format= query_file= events=/dev/null
for arg in "$@"; do
  case $arg in
    --build_event_json_file=*) events=${arg#*=} ;;
    --bazelrc=*)
      cache=$(python3 -c 'import shlex, sys
print(shlex.split(open(sys.argv[1]).read(), comments=True)[1].removeprefix("--repo_contents_cache="))' "${arg#*=}")
      ;;
    --repo_contents_cache=*) cache=${arg#*=} ;;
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
  # The parser of a BUILD file, as Bazel's, refuses a repeated keyword argument.
  for file in $(git ls-files -- '*BUILD.bazel'); do
    if ! python3 -c 'import sys; compile(open(sys.argv[1]).read(), *sys.argv[1:], "exec")' "$file" 2>/dev/null; then
      printf 'ERROR: package contains errors: %s\n' "${file%/*}" >&2
      {
        [[ -z ${STUB_FETCH_FAILS:-} ]] ||
          echo '{"id":{"unconfiguredLabel":{"label":"//external:gone"}},"aborted":{"reason":"LOADING_FAILURE"}}'
        echo '{"id":{"buildFinished":{}},"finished":{"exitCode":{"name":"ANALYSIS_FAILURE","code":7}}}'
        echo '{"id":{"progress":{"opaqueCount":1}},"lastMessage":true}'
      } > "$events"
      exit 7
    fi
  done
  [[ $format != label ]] || exit 0
  [[ $format == streamed_jsonproto && $(<"$query_file") == '//...' ]]
  if [[ -s healthy/BUILD.bazel ]]; then
    if grep -Fq '//broken:b' healthy/BUILD.bazel; then
      printf '{"type":"RULE","rule":{"name":"//healthy:steady","ruleClass":"sh_test","ruleInput":["//broken:b"],"attribute":[{"name":"size","stringValue":"small","explicitlySpecified":true},{"name":"tags","stringListValue":["deadline:61"]}]}}\n'
    else
      printf '{"type":"RULE","rule":{"name":"//healthy:steady","ruleClass":"sh_test"}}\n'
    fi
  fi
  # An emptied package holds every test of the base, as after a break in a .bzl file that all load.
  [[ ! -e broken/BUILD.bazel || -s broken/BUILD.bazel ]] || exit 0
  read -r _ version < bazel/query-input.py
  printf '{"type":"RULE","rule":{"name":"//a:%s_test","ruleClass":"sh_test"}}\n' "$version"
  if [[ -s broken/BUILD.bazel ]]; then
    printf '{"type":"RULE","rule":{"name":"//broken:b","ruleClass":"sh_test"}}\n'
  fi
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
"$BAZEL" build //a:tool
: > "$LEGION_INVENTORY_FINDINGS"
echo "test inventory: complete"
INVENTORY
printf '# candidate\n' > "$root/bazel/query-input.py"
git -C "$root" commit -q -am "change the checker"

: > "$STUB_LOG"
: > "$RULE_LOG"
status=0
output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
  bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?

commands() { awk -F '\t' -v tree="$1" '$1 == tree && $2 != "clean" { print $2 }' "$STUB_LOG" | LC_ALL=C sort | paste -sd ' ' -; }
caches() { awk -F '\t' -v tree="$1" '$1 == tree && $2 != "clean" { print $3 }' "$STUB_LOG" | LC_ALL=C sort -u; }
scratch_cache() { [[ $1 == "$TMPDIR/"* ]] && echo true || echo false; }

echo "case: a change to a checker file"
check "the base tree's graph query and checker both run Bazel" "$(is "$(commands base-tree)" "build info query")"
check "the current checker runs in the candidate checkout without querying again" "$(is "$(commands candidate)" build)"
check "the clean candidate gets both saved graphs" "$(is "$(<"$RULE_LOG.count")" 4)"
check "the candidate's snapshot is queried and replayed" "$(is "$(commands head-tree)" "build info query")"
check "both replays read the committed graphs for their own tree and the comparison base" \
  "$(is "$(LC_ALL=C sort "$RULE_LOG")" $'base-tree\t//a:base_test\t//a:base_test\nhead-tree\t//a:candidate_test\t//a:base_test')"
check "the base tree's contents cache is in scratch" "$(scratch_cache "$(caches base-tree)")"
check "the base tree names no second contents cache" "$(is "$(caches base-tree | wc -l)" 1)"
check "the candidate names the shared contents cache" "$(is "$(caches candidate)" shared)"
check "the candidate's snapshot names the shared contents cache" "$(is "$(caches head-tree)" shared)"
check "a finding that names Bazel is the same finding in both trees" "$(is "$status" 0)"
check "the base tree's contents cache is deleted" "$(is "$(ls -A "$TMPDIR")" "")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: an ignored source changes the candidate graph"
printf '*.LOCAL.*\n' >> "$root/.git/info/exclude"
touch "$root/extra.LOCAL.foo_test.go"
status=0
output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
  bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
check "Git status ignores the extra source" "$(is "$(git -C "$root" status --porcelain)" '')"
check "the ignored source prevents graph reuse" "$(is "$(<"$RULE_LOG.count")" 0)"
check "the candidate can still run its own query" "$(is "$status" 0)"
rm "$root/extra.LOCAL.foo_test.go"

echo "case: an edit during the candidate inventory invalidates the saved graph"
status=0
output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
  EDIT_DURING_INVENTORY=yes bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
check "the candidate started with both saved graphs" "$(is "$(<"$RULE_LOG.count")" 4)"
check "the checker refuses the stale result" "$(is "$status" 1)"
check "the checker explains the change" "$(is "$(grep -c 'candidate changed during inventory' <<< "$output")" 1)"

echo "case: the working tree no longer matches the captured candidate"
printf '# dirty\n' > "$root/bazel/query-input.py"
: > "$RULE_LOG"
: > "$RULE_LOG.count"
status=0
output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
  bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
check "the dirty candidate runs without saved graphs" "$(is "$(<"$RULE_LOG.count")" 0)"
check "the committed replays still use the captured candidate and comparison base" \
  "$(is "$(LC_ALL=C sort "$RULE_LOG")" $'base-tree\t//a:base_test\t//a:base_test\nhead-tree\t//a:candidate_test\t//a:base_test')"
check "checking the working tree still succeeds" "$(is "$status" 0)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: an older base's checker uses the trusted compiler and queries its own comparison graph"
: > "$STUB_LOG"
status=0
output=$(GITHUB_WORKSPACE="$work/trusted" LEGION_TARGET_BAZEL="$work/bazel" \
  LEGION_INVENTORY_BAZEL="$work/bazel" BAZEL="$work/inventory-bazel" LEGION_BASE_SHA="$old_base" \
  bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
check "both replays build and find the compiler in the trusted checkout" "$(is "$(commands trusted)" "build build info info")"
check "the comparison capture and replay both run a graph query" "$(is "$(commands base-tree)" "query query")"
check "the comparison queries use a contents cache in scratch" "$(scratch_cache "$(caches base-tree)")"
check "the comparison queries do not also use the shared cache" "$(is "$(caches base-tree | wc -l)" 1)"
check "the current checker runs in the candidate checkout" "$(is "$(commands candidate)" build)"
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

echo "case: the base does not load, and the change that repairs it changes a checker"
git -C "$root" reset -q --hard "$base"
mkdir "$root/broken"
printf 'go_test(\n    name = "b",\n    tools = ["go"],\n    tools = ["go"],\n)\n' > "$root/broken/BUILD.bazel"
cat > "$root/bazel/test-inventory.sh" <<'INVENTORY'
#!/usr/bin/env bash
set -euo pipefail
base_rules=
while (( $# )); do
  case $1 in
    --rules) ;;
    --base-rules) base_rules=$2 ;;
    *) exit 2 ;;
  esac
  shift 2
done
if [[ -z $base_rules ]]; then
  result='live query'
elif grep -q '"UNLOADED".*"//broken"' "$base_rules"; then
  result=1
elif grep -q '"name":"//broken:b"' "$base_rules"; then
  result='restored rule'
else
  result='missing rule'
fi
printf '%s\t%s\n' "${PWD##*/}" "$result" >> "$RULE_LOG"
cp finding "$LEGION_INVENTORY_FINDINGS"
echo "test inventory: complete"
[[ ! -s finding ]]
INVENTORY
: > "$root/finding"
git -C "$root" add -A
git -C "$root" commit -q -m "base that does not load"
broken_base=$(git -C "$root" rev-parse HEAD)
sed -i 4d "$root/broken/BUILD.bazel"
printf '# candidate\n' > "$root/bazel/query-input.py"
git -C "$root" commit -q -am "repair the base and change a checker"
repaired=$(git -C "$root" rev-parse HEAD)

inventory_against_broken_base() {
  : > "$STUB_LOG"
  : > "$RULE_LOG"
  status=0
  output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$broken_base" \
    bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
}

inventory_against_broken_base
check "the check passes" "$(is "$status" 0)"
check "both checkers of the candidate read a base graph that names the package" \
  "$(is "$(LC_ALL=C sort "$RULE_LOG")" $'base-tree\t1\ncandidate\t1\nhead-tree\t1')"
check "the log names what the base does not load" \
  "$(contains "$output" "^test inventory:.*$broken_base.*//broken")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: the same base, whose query fails because Bazel could not fetch a repository"
STUB_FETCH_FAILS=yes inventory_against_broken_base
check "the check fails" "$(is "$status" 1)"
check "it says that the graph is unread" "$(contains "$output" '^::error::.*UNKNOWN')"
check "no inventory runs" "$(is "$(<"$RULE_LOG")" "")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: the base does not load, and the base's checker finds a fault in the candidate"
printf '{"file":"","message":"a fault"}\n' > "$root/finding"
git -C "$root" commit -q -am "add a fault"
inventory_against_broken_base
check "the trusted candidate run's finding is new" \
  "$(contains "$output" "^::error::.*$broken_base.*a fault")"
check "the check fails" "$(is "$status" 1)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: the broken base's graph reader predates the recovery command"
git -C "$root" reset -q --hard "$broken_base"
sed -i -e '/^if __name__ == "__main__":/,$d' \
  -e '/^        self.unloaded = set()$/d' \
  -e '/^            if record.get("type") == "UNLOADED":$/,+1d' \
  "$root/bazel/bazel_patterns.py"
git -C "$root" commit -q -am "use the older graph reader"
broken_base=$(git -C "$root" rev-parse HEAD)
git -C "$root" restore --source "$repaired" -- broken/BUILD.bazel bazel/bazel_patterns.py
git -C "$root" commit -q -am "repair the package and update the graph reader"
inventory_against_broken_base
check "the repair works against the older reader" "$(is "$status" 0)"
check "the old candidate replay does not receive a fabricated base rule" \
  "$(is "$(LC_ALL=C sort "$RULE_LOG")" $'base-tree\t1\ncandidate\tlive query\nhead-tree\tmissing rule')"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: the recovered base checker still reports a healthy package's existing finding"
git -C "$root" reset -q --hard "$broken_base"
mkdir -p "$root/healthy"
echo 'sh_test(name = "steady", srcs = ["run.sh"])' > "$root/healthy/BUILD.bazel"
echo '{"file":"healthy/BUILD.bazel","message":"//healthy:steady has an existing finding"}' > "$root/finding"
git -C "$root" add -A
git -C "$root" commit -qm "plant an existing finding in a healthy package"
broken_base=$(git -C "$root" rev-parse HEAD)
git -C "$root" restore --source "$repaired" -- broken/BUILD.bazel bazel/bazel_patterns.py
cat > "$root/bazel/test-inventory.sh" <<'INVENTORY'
#!/usr/bin/env bash
: > "$LEGION_INVENTORY_FINDINGS"
echo "test inventory: complete"
INVENTORY
git -C "$root" commit -q -am "repair the package and update the current inventory"
inventory_against_broken_base
check "the finding on both healthy graphs is inherited" "$(is "$status" 0)"
check "both trusted runs recorded the existing finding" \
  "$(is "$(grep -c '^::group::Test inventory on .* using the base checker, exit 1,' <<< "$output" || true)" 2)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: a passing candidate checker cannot hide a trusted finding in the recovered package"
echo '{"file":"broken/BUILD.bazel","message":"//broken:b has a candidate finding"}' >> "$root/finding"
git -C "$root" commit -q -am "plant a finding in the recovered package"
inventory_against_broken_base
check "the new finding fails the check" "$(is "$status" 1)"
check "only the new finding fails the comparison" \
  "$(contains "$output" '^::error::The checker of the change base.*//broken:b has a candidate finding')"
check "the comparison does not blame the healthy finding" \
  "$(is "$(contains "$output" '^::error::.*//healthy:steady has an existing finding')" false)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: a missing holder in a partial base graph cannot establish an inherited finding"
missing='{"file":"healthy/fixture_test.py","message":"healthy/fixture_test.py is in no Bazel test target: add it to a test target"}'
wrapper='{"file":"","message":"//healthy:steady is tagged ci-inner, and no test that is not ci-inner holds it in its data, so nothing runs it"}'
git -C "$root" reset -q --hard "$broken_base"
touch "$root/healthy/fixture_test.py"
printf '%s\n' "$missing" "$wrapper" > "$root/finding"
git -C "$root" add -A
git -C "$root" commit -qm "record a file whose base holder is unreadable"
broken_base=$(git -C "$root" rev-parse HEAD)
git -C "$root" restore --source "$repaired" -- broken/BUILD.bazel bazel/bazel_patterns.py
git -C "$root" commit -q -am "repair the base without restoring the holder"
inventory_against_broken_base
check "a missing holder fails on the candidate even though both checkers found it" "$(is "$status" 1)"
check "the check reports the specific file" \
  "$(contains "$output" '^::error::The checker of the change base.*healthy/fixture_test.py is in no Bazel test target')"
check "the check reports the inner test whose wrapper is missing" \
  "$(contains "$output" '^::error::The checker of the change base.*//healthy:steady is tagged ci-inner, and no test')"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: the same rule-local deadline finding on a dependent of an unloaded package"
git -C "$root" reset -q --hard "$broken_base"
echo 'sh_test(name = "steady", srcs = ["run.sh"], data = ["//broken:b"])' > "$root/healthy/BUILD.bazel"
deadline='{"file":"","message":"//healthy:steady: its deadline of 61 s is longer than its timeout short (60 s), so Bazel ends it before its deadline: give it timeout = \"moderate\" with the reason on that line, or a shorter deadline"}'
printf '%s\n' "$deadline" > "$root/finding"
mkdir -p "$root/.github/workflows"
printf 'test:ci --test_timeout=60,300,900,3600\n' > "$root/.bazelrc"
printf 'jobs:\n  ci:\n    steps:\n      - run: bazel test --config=ci --test_timeout=60,300,900,3600 //...\n' \
  > "$root/.github/workflows/ci.yaml"
git -C "$root" add -A
git -C "$root" commit -q -am "record a deadline that the observed rule exceeds"
broken_base=$(git -C "$root" rev-parse HEAD)
git -C "$root" restore --source "$repaired" -- broken/BUILD.bazel bazel/bazel_patterns.py
cat > "$root/bazel/test-inventory.sh" <<'INVENTORY'
#!/usr/bin/env bash
: > "$LEGION_INVENTORY_FINDINGS"
echo "test inventory: complete"
INVENTORY
git -C "$root" commit -q -am "repair only the unloaded package and update its checker"
dependent_repair=$(git -C "$root" rev-parse HEAD)
inventory_against_broken_base
check "the trusted comparison retains the observed deadline finding" "$(is "$status" 0)"
check "both trusted invocations completed with the same finding" \
  "$(is "$(grep -c '^::group::Test inventory on .* using the base checker, exit 1,' <<< "$output" || true)" 2)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: a claimed deadline finding must match the observed rule"
git -C "$root" reset -q --hard "$broken_base"
sed -i 's/61 s/62 s/g' "$root/finding"
git -C "$root" commit -q -am "report a deadline different from the observed declaration"
broken_claim=$(git -C "$root" rev-parse HEAD)
git -C "$root" restore --source "$dependent_repair" -- broken/BUILD.bazel bazel/bazel_patterns.py bazel/test-inventory.sh
git -C "$root" commit -q -am "repair the base without changing the declared deadline"
broken_base=$broken_claim inventory_against_broken_base
check "the check refuses the unproved deadline finding" "$(is "$status" 1)"
check "the check reports the unproved deadline" \
  "$(contains "$output" '^::error::The checker of the change base.*its deadline of 62 s')"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: matching findings that only name rules do not establish facts about an unread dependency"
git -C "$root" reset -q --hard "$broken_base"
printf '%s\n' '{"file":"","message":"//healthy:steady: the transitive inputs lack a test tool"}' >> "$root/finding"
printf '%s\n' '{"file":"healthy/BUILD.bazel","message":"//healthy:steady: its input //broken:b has a fault"}' >> "$root/finding"
printf '%s\n' '{"file":"healthy/BUILD.bazel","message":"//healthy:steady: the transitive inputs lack a test tool (attached)"}' >> "$root/finding"
git -C "$root" commit -q -am "plant findings whose evidence may be incomplete"
broken_base=$(git -C "$root" rev-parse HEAD)
git -C "$root" restore --source "$dependent_repair" -- broken/BUILD.bazel bazel/bazel_patterns.py bazel/test-inventory.sh
git -C "$root" commit -q -am "repair the base without inventing absent evidence"
inventory_against_broken_base
check "the check refuses the two unsupported findings" "$(is "$status" 1)"
check "the check retains the finding about transitive inputs" \
  "$(contains "$output" '^::error::The checker of the change base.*the transitive inputs lack a test tool')"
check "the check retains the finding about the unloaded rule" \
  "$(contains "$output" '^::error::The checker of the change base.*its input //broken:b has a fault')"
check "the check retains the graph-dependent finding attached to BUILD" \
  "$(contains "$output" '^::error::The checker of the change base.*test tool (attached)')"
check "the provable deadline finding still matches" \
  "$(is "$(contains "$output" '^::error::The checker of the change base.*its deadline of 61 s')" false)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

summary "check-inventory.sh"
