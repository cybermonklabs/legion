#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
unset GITHUB_EVENT_NAME GITHUB_REF LEGION_BASE_KIND LEGION_INVENTORY_BASE_SHA LEGION_INVENTORY_TIME_LIMIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/sh/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export TMPDIR=$work/tmp
mkdir "$TMPDIR"

fake_bazel=$work/bazel
printf '#!/usr/bin/env bash\nexit 0\n' > "$fake_bazel"
chmod +x "$fake_bazel"

git_fixture() {
  git -c user.name='CI test' -c user.email=ci-test@example.com -c init.defaultBranch=main "$@"
}

repo=$work/repo
git_fixture init -q "$repo"
mkdir "$repo/bazel"
cp "$script_dir/check-inventory.sh" "$repo/bazel/check-inventory.sh"
cat > "$repo/bazel/bazel_patterns.py" <<'PY'
import os
from pathlib import Path


class RuleGraph:
    @classmethod
    def load(cls, path):
        Path(path).write_text(f"rules of {os.getcwd()}\n", encoding="utf-8")
        return cls()

    def tests(self):
        return ["//:test"]
PY
cat > "$repo/bazel/test-inventory.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
: > "$LEGION_INVENTORY_FINDINGS"
echo "checker: $(< bazel/checker.py)"
echo "arguments:${*:+ $*}"
while (($# >= 2)); do
  case $1 in
    --rules) echo "rules: $(< "$2")" ;;
    --base-rules) echo "base rules: $(< "$2")" ;;
  esac
  shift 2
done
if [[ -n ${INVENTORY_LEAVES:-} ]]; then
  : > "$INVENTORY_LEAVES"
fi
echo "test inventory: complete"
SH
chmod +x "$repo/bazel/test-inventory.sh"
printf 'base\n' > "$repo/bazel/checker.py"
printf 'only the base has this checker file\n' > "$repo/bazel/only_base.py"
printf '#!/usr/bin/env bash\n' > "$repo/bazel/change-base.sh"
chmod +x "$repo/bazel/change-base.sh"
printf 'base\n' > "$repo/README"
git_fixture -C "$repo" add -A
git_fixture -C "$repo" commit -q -m base
base=$(git -C "$repo" rev-parse HEAD)

printf 'head\n' > "$repo/bazel/checker.py"
printf 'only the head has this checker file\n' > "$repo/bazel/only_head.py"
git_fixture -C "$repo" rm -q bazel/only_base.py
chmod -x "$repo/bazel/change-base.sh"
printf 'head\n' > "$repo/README"
git_fixture -C "$repo" add -A
git_fixture -C "$repo" commit -q -m head
head=$(git -C "$repo" rev-parse HEAD)

head_checkout() {
  git -C "$repo" worktree add -q --detach "$work/$1" "$head"
}

with_base_checkers() {
  local tree=$work/$1
  head_checkout "$1"
  (cd "$tree" && rm -f -- bazel/bazel_patterns.py bazel/change-base.sh bazel/check-inventory.sh bazel/checker.py \
    bazel/only_base.py bazel/only_head.py bazel/test-inventory.sh)
  git -C "$repo" archive "$base" -- bazel/bazel_patterns.py bazel/change-base.sh bazel/check-inventory.sh \
    bazel/checker.py bazel/only_base.py bazel/test-inventory.sh | tar -x -C "$tree"
}

run_check() {
  local tree=$work/$1
  shift
  status=0
  output=$(env "$@" LEGION_BASE_SHA="$base" BAZEL="$fake_bazel" bash "$tree/bazel/check-inventory.sh" 2>&1) || status=$?
  candidate_runs=$(grep -c '^arguments:' <<< "$output" || true)
  arguments=$(sed -n 's/^arguments://p' <<< "$output")
}

matches() { [[ $1 =~ $2 ]] && echo true || echo false; }

reused() {
  check "$1: the check exits 0 (exit $status)" "$(is "$status" 0)"
  check "$1: the candidate tree is checked once" "$(is "$candidate_runs" 1)"
  check "$1: the candidate run gets --rules and --base-rules (arguments:$arguments)" \
    "$(matches "$arguments" '^ --rules [^ ]+/candidate\.rules --base-rules [^ ]+/comparison\.rules$')"
  check "$1: --rules is the graph captured from the head" "$(contains "$output" '^rules: rules of .*/head-tree$')"
  check "$1: --base-rules is the graph captured from the base" "$(contains "$output" '^base rules: rules of .*/base-tree$')"
}

queried() {
  check "$1: the check exits 0 (exit $status)" "$(is "$status" 0)"
  check "$1: the candidate tree is checked once" "$(is "$candidate_runs" 1)"
  check "$1: the candidate run gets no rule graph (arguments:$arguments)" "$(is "$arguments" '')"
  check "$1: the log names the case" \
    "$(contains "$output" "^test inventory: the candidate run queries the rule graphs again (the checkout is not $head, with or without the checker files of $base)$")"
}

with_base_checkers base-checkers
run_check base-checkers
reused "the head with the base's checker files"
check "the head with the base's checker files: the candidate run uses the base's checker" \
  "$(contains "$output" '^checker: base$')"
check "the head with the base's checker files: the log names the case" \
  "$(contains "$output" "^test inventory: the candidate run reuses the captured rule graphs (its checker files are $base's)$")"

with_base_checkers other-file
printf 'changed\n' > "$work/other-file/README"
run_check other-file
queried "the head with the base's checker files and another changed file"

with_base_checkers foreign-checker
printf 'neither\n' > "$work/foreign-checker/bazel/checker.py"
run_check foreign-checker
queried "the head with a checker file that is not the base's"

with_base_checkers untracked
printf 'notes\n' > "$work/untracked/notes.txt"
run_check untracked
queried "the head with the base's checker files and an untracked file"

with_base_checkers mode
chmod -x "$work/mode/bazel/change-base.sh"
run_check mode
queried "the head with the base's checker bytes in another mode"

with_base_checkers head-checker-kept
git -C "$work/head-checker-kept" checkout -q -- bazel/only_head.py
run_check head-checker-kept
queried "the head with the base's checker files and a checker file that the base lacks"

head_checkout head
run_check head
reused "the head itself"
check "the head itself: the candidate run uses the head's checker" "$(contains "$output" '^checker: head$')"
check "the head itself: the log names the case" \
  "$(contains "$output" "^test inventory: the candidate run reuses the captured rule graphs (the checkout is $head)$")"

with_base_checkers leaves
run_check leaves INVENTORY_LEAVES=left.txt
check "a candidate that changes during its run fails the check (exit $status)" "$(is "$status" 1)"
check "a candidate that changes during its run is named" \
  "$(contains "$output" '^::error::The candidate changed during inventory. Run the check again.$')"

summary "check-inventory.sh's reuse of the captured rule graphs"
