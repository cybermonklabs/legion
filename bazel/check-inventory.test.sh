#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

parts=(graphs moves replays)
group=${1-all}
known=
for part in all "${parts[@]}"; do [[ $group != "$part" ]] || known=1; done
if [[ -z $known ]] || (( $# > 1 )); then
  echo "usage: ${0##*/} [graphs|moves|replays]" >&2
  exit 2
fi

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
# A remote executor's runfiles are read-only, and cp keeps their mode; the test rewrites these copies.
chmod u+w "$root/bazel/check-inventory.sh" "$root/bazel/bazel_patterns.py"

if [[ $group == all || $group == graphs ]]; then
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
fi

cat > "$work/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
cache=shared command= format= query_file=
for arg in "$@"; do
  case $arg in
    --bazelrc=*)
      # check-inventory.sh writes one line: common "--repo_contents_cache=PATH".
      IFS= read -r rc < "${arg#*=}"
      [[ $rc =~ ^common\ \"--repo_contents_cache=([^\"]+)\"$ ]]
      cache=${BASH_REMATCH[1]}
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
  [[ $format == streamed_jsonproto && $(<"$query_file") == '//...' ]]
  read -r _ version < bazel/query-input.py
  printf '{"type":"RULE","rule":{"name":"//a:%s_test","ruleClass":"sh_test"}}\n' "$version"
  if [[ ${MOVE_GRAPH:-} == "$version" ]]; then
    printf '{"type":"RULE","rule":{"name":"//pkg:middle","ruleClass":"sh_test"}}\n'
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
printf '%s:%s\n' "${PWD##*/}" "$(<bazel/slow_tests.py)" >> "$RULE_LOG.checker"
rules= base_rules=
while (( $# )); do
  case $1 in
    --rules) rules=$2 ;;
    --base-rules) base_rules=$2 ;;
    *) exit 2 ;;
  esac
  shift 2
done
jq -nr --arg tree "${PWD##*/}" --slurpfile rules "$rules" --slurpfile base "$base_rules" '
  def rule_name: if length == 1 and (.[0].rule.name | type) == "string" then .[0].rule.name else error("expected one rule") end;
  [$tree, ($rules | rule_name), ($base | rule_name)] | join("\t")' >> "$RULE_LOG"
"$BAZEL" build //bazel/bun:typescript
"$BAZEL" info bazel-bin
printf '{"file":"","message":"%s build //bazel/bun:typescript failed"}\n' "$BAZEL" > "$LEGION_INVENTORY_FINDINGS"
echo "test inventory: complete"
exit 1
INVENTORY

sed 's|bazel/sh/timed_service.bzl|bazel/sh/defs.bzl|' "$script_dir/bazel_patterns.py" > "$root/bazel/bazel_patterns.py"
printf 'original\n' > "$root/bazel/slow_tests.py"
git -C "$root" add bazel/slow_tests.py
git -C "$root" commit -q -am "base with saved comparison graph support"
base=$(git -C "$root" rev-parse HEAD)
printf 'reviewed\n' > "$root/bazel/slow_tests.py"
git -C "$root" commit -q -am "teach the checker to count moved shards"
reviewed=$(git -C "$root" rev-parse HEAD)
reviewed_blob=$(git -C "$root" rev-parse HEAD:bazel/slow_tests.py)
printf 'candidate\n' > "$root/bazel/slow_tests.py"
cp "$script_dir/bazel_patterns.py" "$root/bazel/"

cat > "$root/bazel/test-inventory.sh" <<'INVENTORY'
#!/usr/bin/env bash
set -euo pipefail
printf '%s:%s\n' "${PWD##*/}" "$(<bazel/slow_tests.py)" >> "$RULE_LOG.checker"
printf '%s\n' "$#" > "$RULE_LOG.count"
python3 -c 'import sys; sys.path.insert(0, "bazel"); import bazel_patterns'
if [[ ${EDIT_DURING_INVENTORY:-} == yes ]]; then
  printf 'changed\n' >> bazel/query-input.py
elif [[ -n ${EDIT_DURING_INVENTORY:-} && $(pwd -P) == "$(cd "$INVENTORY_TREE" && pwd -P)" ]]; then
  # A checkout of the same repository that a build writes into while the candidate's inventory runs.
  printf 'changed\n' >> "$EDIT_DURING_INVENTORY/bazel/query-input.py"
  touch "$EDIT_DURING_INVENTORY/build-output"
  git -C "$EDIT_DURING_INVENTORY" add bazel/query-input.py
fi
[[ -z ${INVENTORY_SLEEP:-} ]] || sleep "$INVENTORY_SLEEP"
"$BAZEL" build //a:tool
if [[ -n ${FINDING_ON_PASS:-} ]]; then
  printf '{"file":"","message":"%s"}\n' "$FINDING_ON_PASS" > "$LEGION_INVENTORY_FINDINGS"
else
  : > "$LEGION_INVENTORY_FINDINGS"
fi
echo "test inventory: complete"
INVENTORY
printf '# candidate\n' > "$root/bazel/query-input.py"
git -C "$root" commit -q -am "change the checker"

: > "$STUB_LOG"
: > "$RULE_LOG"
if [[ $group == all || $group == graphs ]]; then
  status=0
  output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL -u PYTHONDONTWRITEBYTECODE -u PYTHONPYCACHEPREFIX \
    BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
    bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
fi

commands() { awk -F '\t' -v tree="$1" '$1 == tree && $2 != "clean" { print $2 }' "$STUB_LOG" | LC_ALL=C sort | paste -sd ' ' -; }
caches() { awk -F '\t' -v tree="$1" '$1 == tree && $2 != "clean" { print $3 }' "$STUB_LOG" | LC_ALL=C sort -u; }
scratch_cache() { [[ $1 == "$TMPDIR/"* ]] && echo true || echo false; }

if [[ $group == all || $group == graphs ]]; then
  echo "case: a change to a checker file"
  check "the base tree's graph query and checker both run Bazel" "$(is "$(commands base-tree)" "build info query")"
  check "the current checker runs in the candidate checkout without querying again" "$(is "$(commands candidate)" build)"
  check "the clean candidate reuses both graphs from the reader that names bazel/sh/defs.bzl" "$(is "$(<"$RULE_LOG.count")" 4)"
  check "importing a checker module leaves no new files in the candidate" "$(is "$(git -C "$root" ls-files --others)" "")"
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

  echo "case: the candidate has a pointer and the graph checkout can expand it"
  printf 'bazel/query-input.py filter=lfs\n' > "$root/.git/info/attributes"
  git -C "$root" config filter.lfs.smudge 'if test "${GIT_LFS_SKIP_SMUDGE:-}" = 1; then cat; else sed s/candidate/materialized/; fi'
  git -C "$root" config filter.lfs.clean 'sed s/materialized/candidate/'
  git -C "$root" diff --quiet HEAD --
  : > "$RULE_LOG"
  status=0
  output=$(env -u GIT_LFS_SKIP_SMUDGE -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
    bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
  check "the graph checkout keeps the candidate pointer" "$(is "$(grep -c 'head-tree.*//a:candidate_test' "$RULE_LOG")" 1)"
  check "a filtered candidate uses a fresh graph" "$(is "$(<"$RULE_LOG.count")" 0)"
  check "the filtered candidate still passes inventory" "$(is "$status" 0)"
  rm "$root/.git/info/attributes"
  git -C "$root" config --remove-section filter.lfs

  echo "case: Bazel ignores directories, not files with the same names"
  mkdir -p "$root/bazel/node_modules" "$root/.jj" "$root/.worktrees"
  touch "$root/bazel/node_modules/input" "$root/.jj/input" "$root/.worktrees/input"
  status=0
  output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
    bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
  check "files under excluded directories allow reuse of both graphs" "$(is "$(<"$RULE_LOG.count")" 4)"
  check "the candidate with excluded directories passes" "$(is "$status" 0)"
  rm "$root/bazel/node_modules/input" "$root/.jj/input" "$root/.worktrees/input"
  rmdir "$root/bazel/node_modules" "$root/.jj" "$root/.worktrees"

  echo "case: an index flag can hide an edit from Git"
  for flag in assume-unchanged skip-worktree; do
    git -C "$root" update-index "--$flag" bazel/query-input.py
    printf 'changed\n' >> "$root/bazel/query-input.py"
    git -C "$root" diff --quiet HEAD --
    : > "$RULE_LOG.count"
    status=0
    output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
      bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
    check "$flag prevents graph reuse" "$(is "$(<"$RULE_LOG.count")" 0)"
    check "the candidate with $flag can still run its own query" "$(is "$status" 0)"
    git -C "$root" update-index "--no-$flag" bazel/query-input.py
    git -C "$root" restore -- bazel/query-input.py
  done

  echo "case: a file ignored by Git can change a Bazel glob"
  mkdir -p "$root/bazel/__pycache__"
  for extra in extra.LOCAL.foo_test.go bazel/__pycache__/example.pyc bazel/node_modules .jj .worktrees; do
    printf '/%s\n' "$extra" >> "$root/.git/info/exclude"
    touch "$root/$extra"
    : > "$RULE_LOG.count"
    status=0
    output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
      bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
    check "Git status ignores $extra" "$(is "$(git -C "$root" status --porcelain)" '')"
    check "$extra prevents graph reuse" "$(is "$(<"$RULE_LOG.count")" 0)"
    check "the candidate with $extra can still run its own query" "$(is "$status" 0)"
    rm "$root/$extra"
  done

  echo "case: an edit during the candidate inventory invalidates the saved graph"
  status=0
  output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
    EDIT_DURING_INVENTORY=yes bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
  check "the candidate started with both saved graphs" "$(is "$(<"$RULE_LOG.count")" 4)"
  check "the checker refuses the stale result" "$(is "$status" 1)"
  check "the checker explains the change" "$(is "$(grep -c 'candidate changed during inventory' <<< "$output")" 1)"

  echo "case: a build writes into another worktree of the repository during the inventory"
  inventory_tree=$work/inventory-tree
  git -C "$root" worktree add --quiet --detach "$inventory_tree" HEAD
  git -C "$root" restore -- bazel/query-input.py
  for edited in "$root" "$inventory_tree"; do
    : > "$RULE_LOG.count"
    status=0
    output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
      EDIT_DURING_INVENTORY="$edited" INVENTORY_TREE="$inventory_tree" bash "$inventory_tree/bazel/check-inventory.sh" 2>&1) ||
      status=$?
    check "the inventory's own checkout started with both saved graphs (${edited##*/})" "$(is "$(<"$RULE_LOG.count")" 4)"
    if [[ $edited == "$root" ]]; then
      check "edits in the other worktree leave the result valid" "$(is "$status" 0)"
      check "the other worktree holds the edits" "$(is "$(git -C "$root" status --porcelain | wc -l)" 2)"
      git -C "$root" restore --staged --worktree -- bazel/query-input.py
      rm -- "$root/build-output"
    else
      check "the same edits in the inventory's own checkout are refused" "$(is "$status" 1)"
      check "the refusal explains the change" "$(is "$(grep -c 'candidate changed during inventory' <<< "$output")" 1)"
    fi
  done
  git -C "$root" worktree remove --force "$inventory_tree"
fi

if [[ $group == all || $group == replays ]]; then
  echo "case: LEGION_INVENTORY_TIME_LIMIT bounds each inventory"
  for given in 'abc 0' '1 3' '30 3'; do
    read -r limit sleep_for <<< "$given"
    status=0
    output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
      LEGION_INVENTORY_TIME_LIMIT="$limit" INVENTORY_SLEEP="$sleep_for" bash "$root/bazel/check-inventory.sh" 2>&1) ||
      status=$?
    case $limit in
      abc)
        check "a limit that is not a number stops the check" "$(is "$status" 2)"
        check "it names the variable" "$(is "$(grep -c 'LEGION_INVENTORY_TIME_LIMIT must be 1 to 9999 seconds, not abc' <<< "$output")" 1)"
        ;;
      1)
        check "an inventory that runs past the limit fails" "$(is "$status" 1)"
        check "the timeout is UNKNOWN, not a pass" "$(contains "$output" 'is UNKNOWN: expected "test inventory: complete" and exit 0 or 1, got exit 124.')"
        ;;
      30)
        check "an inventory within a longer limit passes" "$(is "$status" 0)"
        ;;
    esac
  done

  echo "case: with the checker unchanged, only the candidate's inventory runs, and its records are read"
  candidate=$(git -C "$root" rev-parse HEAD)
  for finding in '' 'a finding of a passing inventory'; do
    status=0
    output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$candidate" \
      FINDING_ON_PASS="$finding" bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
    if [[ -z $finding ]]; then
      check "a passing inventory with no record passes" "$(is "$status" 0)"
      check "the check says the checker is unchanged" "$(contains "$output" 'test inventory: the checker is unchanged')"
      check "only the candidate's inventory runs" "$(is "$(grep -c '^::group::Test inventory on' <<< "$output")" 1)"
    else
      check "a passing inventory with a record fails" "$(is "$status" 1)"
      check "the record makes the result UNKNOWN" "$(contains "$output" 'is UNKNOWN: invalid completed result (exit 0)')"
      check "the reader names the passing record" "$(contains "$output" 'exit 0 with error findings')"
    fi
  done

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
fi

if [[ $group == all || $group == moves ]]; then
  echo "case: two moves between passed inventories"
  moves=$work/moves
  mkdir -p "$moves/bazel"
  cp "$script_dir/"{check-inventory.sh,bazel_patterns.py,ratchet_moves.py,size_ratchet.py,slow_tests.py} "$moves/bazel/"
  git -C "$moves" init -q
  git -C "$moves" config user.email test@example.com
  git -C "$moves" config user.name test
  cat > "$moves/bazel/test-inventory.sh" <<'INVENTORY'
set -eu
: > "$LEGION_INVENTORY_FINDINGS"
if grep -q '^//pkg:last' bazel/test-size-exceptions.tsv; then
  if grep -q 'middle' bazel/test-size-exceptions.tsv; then echo 'unresolved source: middle'; exit 1; fi
  grep -Fxq $'//pkg:last\tmedium\tmoderate\t300\t//pkg:first' bazel/test-size-exceptions.tsv
  grep -Fxq $'//pkg:last\t-\t-\tmoved from //pkg:first' bazel/slow-tests.tsv
  echo checked >> "$RULE_LOG.moves"
fi
echo "test inventory: complete"
INVENTORY
  move_row() {
    printf '//pkg:%s\tmedium\tmoderate\t%s\t//pkg:%s\n' "$1" "${3:-300}" "$2" >> "$moves/bazel/test-size-exceptions.tsv"
    printf '//pkg:%s\t-\t-\tmoved from //pkg:%s\n' "$1" "$2" >> "$moves/bazel/slow-tests.tsv"
  }
  move_commit() {
    git -C "$moves" add bazel
    git -C "$moves" commit -qm "$1"
    git -C "$moves" rev-parse HEAD
  }
  move_check() {
    : > "$RULE_LOG.moves"
    status=0
    output=$(env BAZEL="$work/bazel" LEGION_BASE_SHA="$move_base" GITHUB_REF=refs/heads/main \
      GITHUB_EVENT_NAME="${1:-push}" LEGION_BASE_KIND=merged-range bash "$moves/bazel/check-inventory.sh" 2>&1) || status=$?
    checked=$(wc -l < "$RULE_LOG.moves")
  }
  printf '# base\n' > "$moves/bazel/query-input.py"
  printf '//pkg:first\tmedium\tmoderate\t300\n' > "$moves/bazel/test-size-exceptions.tsv"
  : > "$moves/bazel/slow-tests.tsv"
  move_base=$(move_commit first)
  for mode in changed ambiguous missing paired; do
    git -C "$moves" checkout -q --detach "$move_base"
    : > "$moves/bazel/test-size-exceptions.tsv"
    budget=300
    if [[ $mode == changed ]]; then budget=250; fi
    move_row middle first "$budget"
    if [[ $mode == ambiguous ]]; then move_row duplicate first; fi
    if [[ $mode == missing ]]; then : > "$moves/bazel/slow-tests.tsv"; fi
    middle=$(move_commit middle)
    printf '# candidate\n' > "$moves/bazel/query-input.py"
    : > "$moves/bazel/test-size-exceptions.tsv"
    : > "$moves/bazel/slow-tests.tsv"
    move_row last middle
    last=$(move_commit last)
    move_check
    if [[ $mode == paired ]]; then
      check "both checkers see the original source after two moves" "$(is "$status:$checked" '0:2')"
      check "the checked-out ledgers stay unchanged" "$(is "$(git -C "$moves" status --porcelain)" '')"
    else
      check "the $mode intermediate transfer stays refused" "$(is "$status:$checked" '1:0')"
      check "the $mode transfer keeps the immediate source" "$(contains "$output" 'unresolved source: middle')"
    fi
  done
  for graph in base candidate; do
    MOVE_GRAPH=$graph move_check
    check "a conflicting intermediate in the $graph graph stops the comparison" "$(is "$status:$checked" '1:0')"
    check "the diagnostic identifies the intermediate" "$(contains "$output" 'intermediate test //pkg:middle')"
  done
  move_check pull_request
  check "a pull request cannot supply a transfer history" "$(is "$status:$checked" '1:0')"
  side=$(git -C "$moves" commit-tree "$last^{tree}" -p "$move_base" -p "$middle" -m side)
  git -C "$moves" checkout -q --detach "$side"
  move_check
  check "a move only in the second parent stays refused" "$(is "$status:$checked" '1:0')"

  : > "$moves/bazel/test-size-exceptions.tsv"
  : > "$moves/bazel/slow-tests.tsv"
  move_row first middle
  move_base=$(move_commit cycle-base)
  away=$(git -C "$moves" commit-tree "$middle^{tree}" -p "$move_base" -m away)
  back=$(git -C "$moves" commit-tree "$move_base^{tree}" -p "$away" -m back)
  git -C "$moves" checkout -q --detach "$back"
  move_check
  check "a transfer cycle with identical endpoints stops the comparison" "$(is "$status:$checked" '1:0')"
  check "the diagnostic names the cycle" "$(contains "$output" '//pkg:first -> //pkg:middle -> //pkg:first')"
fi

if [[ $group == all || $group == replays ]]; then
  echo "case: only the reviewed moved-shard checker may replace the old one in both replays"
  shard_replay() {
    sed -e "s/^  shard_base=.*/  shard_base=$1/" -e "s/^  shard_change=.*/  shard_change=$2/" \
      -e "s/^  shard_blob=.*/  shard_blob=$3/" "$script_dir/check-inventory.sh" > "$root/bazel/check-inventory.sh"
    : > "$RULE_LOG.checker"
    status=0
    output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$base" \
      bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
    copies=$(LC_ALL=C sort "$RULE_LOG.checker")
  }
  shard_replay "$base" "$reviewed" "$reviewed_blob"
  check "both replays use the reviewed checker and the current inventory uses its own" \
    "$(is "$status:$copies" $'0:base-tree:reviewed\ncandidate:candidate\nhead-tree:reviewed')"
  shard_replay "$old_base" "$reviewed" "$reviewed_blob"
  check "another comparison base keeps its own checker" \
    "$(is "$status:$copies" $'0:base-tree:original\ncandidate:candidate\nhead-tree:original')"
  unrelated=$(git -C "$root" commit-tree -m 'unrelated checker' "$reviewed^{tree}")
  shard_replay "$base" "$unrelated" "$reviewed_blob"
  check "an unrelated change with the same checker does not replace the base checker" \
    "$(is "$status:$copies" $'0:base-tree:original\ncandidate:candidate\nhead-tree:original')"
  shard_replay "$base" "$reviewed" "$(git -C "$root" rev-parse HEAD:bazel/slow_tests.py)"
  check "a wrong checker digest stops before either replay" "$(is "$status:$copies" '1:')"
  check "the error names the content mismatch" "$(contains "$output" 'does not match its reviewed contents')"
  shard_replay "$base" "$old_base" "$reviewed_blob"
  check "a missing checker stops before either replay" "$(is "$status:$copies" '1:')"
  check "the error names the missing checker" "$(contains "$output" 'could not read the merged slow-test checker')"
  shard_replay "$base" 0000000000000000000000000000000000000000 "$reviewed_blob"
  check "unavailable history stops the comparison" "$(is "$status:$copies" '1:')"
  check "the error names the unavailable history" "$(contains "$output" 'could not check the ancestry')"

  echo "case: the passed inventory predates the checker for a newly added shard"
  checkpoint_replay() {
    sed -e "s/^inventory_start=.*/inventory_start=$old_base/" -e "s/^inventory_checked=.*/inventory_checked=$base/" \
      -e "s/^    shard_change=.*/    shard_change=$1/" -e "s/^    shard_blob=.*/    shard_blob=$2/" \
      "$script_dir/check-inventory.sh" > "$root/bazel/check-inventory.sh"
    : > "$RULE_LOG.checker"
    status=0
    output=$(env -u LEGION_TARGET_BAZEL -u LEGION_INVENTORY_BAZEL BAZEL="$work/bazel" LEGION_BASE_SHA="$old_base" \
      GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/main LEGION_BASE_KIND=merged-range \
      bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?
    copies=$(LC_ALL=C sort "$RULE_LOG.checker")
  }
  checkpoint_replay "$reviewed" "$reviewed_blob"
  check "the passed inventory uses only the reviewed added-shard checker on both replay trees" \
    "$(is "$status:$copies" $'0:base-tree:reviewed\ncandidate:candidate\nhead-tree:reviewed')"
  checkpoint_replay "$unrelated" "$reviewed_blob"
  check "an unrelated added-shard checker cannot replace the passed inventory's checker" \
    "$(is "$status:$copies" $'0:base-tree:original\ncandidate:candidate\nhead-tree:original')"
  checkpoint_replay "$reviewed" "$(git -C "$root" rev-parse HEAD:bazel/slow_tests.py)"
  check "a different added-shard checker stops both replays" "$(is "$status:$copies" '1:')"

  echo "case: a passed main inventory separates two moves of the same test budget"
  inventory_base() {
    sed -e "s/^inventory_start=.*/inventory_start=${5:-$base}/" -e "s/^inventory_checked=.*/inventory_checked=$1/" \
      -e '/^export LEGION_BASE_SHA=/q' "$script_dir/check-inventory.sh" > "$root/bazel/check-inventory.sh"
    printf 'printf "%%s:%%s\\n" "$LEGION_BASE_SHA" "${base_rules:+saved}"\n' >> "$root/bazel/check-inventory.sh"
    GITHUB_EVENT_NAME="$3" GITHUB_REF="$4" LEGION_BASE_SHA="$2" LEGION_BASE_KIND="${6:-merged-range}" \
      bash "$root/bazel/check-inventory.sh" --base-rules "$RULE_LOG" | tail -n 1
  }
  main=refs/heads/main
  check "the next push checks from the passed inventory without the old base graph" \
    "$(is "$(inventory_base "$reviewed" "$base" push "$main")" "$reviewed:")"
  check "a pull request keeps its base and graph" \
    "$(is "$(inventory_base "$reviewed" "$base" pull_request "$main")" "$base:saved")"
  check "another branch keeps its base" \
    "$(is "$(inventory_base "$reviewed" "$base" push refs/heads/other)" "$base:saved")"
  check "another kind of comparison keeps its base" \
    "$(is "$(inventory_base "$reviewed" "$base" push "$main" "$base" pull-request)" "$base:saved")"
  check "a newer passed run keeps its base" \
    "$(is "$(inventory_base "$reviewed" "$reviewed" push "$main")" "$reviewed:saved")"
  check "the checkpoint must follow the base on the first-parent chain" \
    "$(is "$(inventory_base "$reviewed" "$unrelated" push "$main" "$unrelated")" "$unrelated:saved")"
  check "the checkpoint must precede the candidate on the first-parent chain" \
    "$(is "$(inventory_base "$unrelated" "$base" push "$main")" "$base:saved")"
  check "the candidate cannot cover its own changes" \
    "$(is "$(inventory_base "$(git -C "$root" rev-parse HEAD)" "$base" push "$main")" "$base:saved")"
fi

summary "check-inventory.sh"
