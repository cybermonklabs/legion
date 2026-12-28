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
cp "$script_dir/check-inventory.sh" "$script_dir/bazel_patterns.py" "$root/bazel/"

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
      } > "$events"
      exit 7
    fi
  done
  [[ $format != label ]] || exit 0
  [[ $format == streamed_jsonproto && $(<"$query_file") == '//...' ]]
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
"$BAZEL" build //a:tool
: > "$LEGION_INVENTORY_FINDINGS"
echo "test inventory: complete"
INVENTORY
printf '# candidate\n' > "$root/bazel/query-input.py"
git -C "$root" commit -q -am "change the checker"
printf '# dirty\n' > "$root/bazel/query-input.py"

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
  "$(is "$(LC_ALL=C sort "$RULE_LOG")" $'candidate\t1\nhead-tree\t1')"
check "the log names what the base does not load" \
  "$(contains "$output" "the comparison base $broken_base does not load //broken")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: the same base, whose query fails because Bazel could not fetch a repository"
STUB_FETCH_FAILS=yes inventory_against_broken_base
check "the check fails" "$(is "$status" 1)"
check "it says that the graph is unread" "$(contains "$output" 'could not capture the candidate and comparison rule graphs; comparison UNKNOWN')"
check "no inventory runs" "$(is "$(<"$RULE_LOG")" "")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: the base does not load, and the base's checker finds a fault in the candidate"
printf '{"file":"","message":"a fault"}\n' > "$root/finding"
git -C "$root" commit -q -am "add a fault"
inventory_against_broken_base
check "the finding is new, since the base's own findings are unknown" \
  "$(contains "$output" "::error::The checker of the change base ($broken_base) finds in this tree: a fault")"
check "the check fails" "$(is "$status" 1)"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

echo "case: the broken base's graph reader predates the recovery command"
git -C "$root" reset -q --hard "$broken_base"
sed -i -e '/^if __name__ == "__main__":/,$d' \
  -e '/^    def filled(self, tested):/,/^    def _attribute/{ /^    def _attribute/!d; }' \
  "$root/bazel/bazel_patterns.py"
git -C "$root" commit -q -am "use the older graph reader"
broken_base=$(git -C "$root" rev-parse HEAD)
git -C "$root" restore --source "$repaired" -- broken/BUILD.bazel bazel/bazel_patterns.py
git -C "$root" commit -q -am "repair the package and update the graph reader"
inventory_against_broken_base
check "the repair works against the older reader" "$(is "$status" 0)"
check "the old checker sees the restored rule, while the updated checker queries again" \
  "$(is "$(LC_ALL=C sort "$RULE_LOG")" $'candidate\tlive query\nhead-tree\trestored rule')"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

summary "check-inventory.sh"
