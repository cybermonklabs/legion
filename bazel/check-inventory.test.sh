#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/sh/test-lib.sh"

work=$(mktemp -d)
trap 'chmod -R u+w -- "$work"; rm -rf -- "$work"' EXIT
root=$work/candidate
export STUB_LOG=$work/commands TMPDIR="$work/tmp #1"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
mkdir -p "$root/bazel" "$TMPDIR"
cp "$script_dir/check-inventory.sh" "$script_dir/bazel_patterns.py" "$root/bazel/"

cat > "$work/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
cache=shared command=
for arg in "$@"; do
  case $arg in
    --bazelrc=*)
      cache=$(python3 -c 'import shlex, sys
print(shlex.split(open(sys.argv[1]).read(), comments=True)[1].removeprefix("--repo_contents_cache="))' "${arg#*=}")
      ;;
    --repo_contents_cache=*) cache=${arg#*=} ;;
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
  printf '{"type":"RULE","rule":{"name":"//a:a_test","ruleClass":"sh_test"}}\n'
fi
STUB
chmod +x "$work/bazel"

cat > "$root/bazel/test-inventory.sh" <<'INVENTORY'
#!/usr/bin/env bash
set -euo pipefail
"$BAZEL" build //a:tool
printf '{"file":"","message":"%s build //a:tool failed"}\n' "$BAZEL" > "$LEGION_INVENTORY_FINDINGS"
echo "test inventory: complete"
exit 1
INVENTORY

git -C "$root" init -q
git -C "$root" config user.email test@example.com
git -C "$root" config user.name test
git -C "$root" add -A
git -C "$root" commit -q -m base
base=$(git -C "$root" rev-parse HEAD)

cat > "$root/bazel/test-inventory.sh" <<'INVENTORY'
#!/usr/bin/env bash
set -euo pipefail
"$BAZEL" build //a:tool
: > "$LEGION_INVENTORY_FINDINGS"
echo "test inventory: complete"
INVENTORY
git -C "$root" commit -q -am "change the checker"

status=0
output=$(BAZEL=$work/bazel LEGION_BASE_SHA=$base bash "$root/bazel/check-inventory.sh" 2>&1) || status=$?

commands() { awk -F '\t' -v tree="$1" '$1 == tree && $2 != "clean" { print $2 }' "$STUB_LOG" | LC_ALL=C sort | paste -sd ' ' -; }
caches() { awk -F '\t' -v tree="$1" '$1 == tree && $2 != "clean" { print $3 }' "$STUB_LOG" | LC_ALL=C sort -u; }

echo "case: a change to a checker file"
check "the base tree's graph query and checker both run Bazel" "$(is "$(commands base-tree)" "build query")"
check "the candidate's graph query and checker both run Bazel" "$(is "$(commands candidate)" "build query")"
check "the base checker runs Bazel in the candidate's snapshot" "$(is "$(commands head-tree)" build)"
check "each Bazel command of the base tree names one contents cache of its own" \
  "$(contains "$(caches base-tree)" "^$TMPDIR/[^/]*/base-repo-contents$")"
check "the base tree names no second contents cache" "$(is "$(caches base-tree | wc -l)" 1)"
check "the candidate names the shared contents cache" "$(is "$(caches candidate)" shared)"
check "the candidate's snapshot names the shared contents cache" "$(is "$(caches head-tree)" shared)"
check "a finding that names Bazel is the same finding in both trees" "$(is "$status" 0)"
check "the base tree's contents cache is deleted" "$(is "$(ls -A "$TMPDIR")" "")"
[[ $FAIL == 0 ]] || printf '%s\n' "$output"

summary "check-inventory.sh"
