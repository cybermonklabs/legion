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

git_fixture() {
  git -c user.name='CI test' -c user.email=ci-test@example.com -c init.defaultBranch=main -c maintenance.auto=false "$@"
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
        checker = Path("bazel/checker.py").read_text(encoding="utf-8").strip()
        readme = Path("README").read_text(encoding="utf-8").strip()
        if os.environ.get("QUERY_NEEDS_MATCHING_CHECKER") and checker != readme:
            raise SystemExit(f"the query of {os.getcwd()} fails: bazel/checker.py is {checker}, README is {readme}")
        changed = os.environ.get("QUERY_CHANGES_CHECKER")
        if changed and readme == "head":
            inventory = Path("bazel/test-inventory.sh")
            first, rest = inventory.read_text(encoding="utf-8").split("\n", 1)
            inventory.write_text(f'{first}\necho "the query changed this checker"\n{rest}', encoding="utf-8")
            with open(changed, "a", encoding="utf-8") as record:
                record.write(f"{os.getcwd()}\n")
        added = os.environ.get("QUERY_ADDS_CHECKERS")
        if added and readme == "head":
            for planted in ("bazel/json.py", "bazel/go/__init__.py", "bazel/__pycache__/json.cpython-311.pyc", "planted/__init__.py"):
                Path(planted).parent.mkdir(exist_ok=True)
                Path(planted).write_text("the query planted this module\n", encoding="utf-8")
            Path("bazel/shlex").symlink_to("../planted")
            with open(added, "a", encoding="utf-8") as record:
                record.write(f"{os.getcwd()}\n")
        Path(path).write_text(f"rules of {os.getcwd()} with checker {checker}\n", encoding="utf-8")
        return cls()

    def tests(self):
        return ["//:test"]
PY
cat > "$repo/bazel/test-inventory.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
cd "${BASH_SOURCE[0]%/*}/.."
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
printf '#!/usr/bin/env bash\n' > "$repo/bazel/change-base.sh"
chmod +x "$repo/bazel/test-inventory.sh" "$repo/bazel/change-base.sh"
printf 'base\n' > "$repo/bazel/checker.py"
printf 'only the base has this checker file\n' > "$repo/bazel/only_base.py"
printf '__pycache__/\n' > "$repo/.gitignore"
printf 'base\n' > "$repo/README"
git_fixture -C "$repo" add -A
git_fixture -C "$repo" commit -q -m base

printf 'head\n' > "$repo/bazel/checker.py"
printf 'only the head has this checker file\n' > "$repo/bazel/only_head.py"
rm "$repo/bazel/only_base.py"
chmod -x "$repo/bazel/change-base.sh"
printf 'head\n' > "$repo/README"
git_fixture -C "$repo" add -A
git_fixture -C "$repo" commit -q -m head
{ read -r head && read -r base; } < <(git -C "$repo" rev-parse HEAD HEAD~)

template=$work/template
git clone -q --shared "$repo" "$template"

head_checkout() {
  cp -a "$template" "$1"
}

with_base_checkers() {
  head_checkout "$1"
  printf 'base\n' > "$1/bazel/checker.py"
  printf 'only the base has this checker file\n' > "$1/bazel/only_base.py"
  rm "$1/bazel/only_head.py"
  chmod +x "$1/bazel/change-base.sh"
}

with_other_file() {
  with_base_checkers "$1"
  printf 'changed\n' > "$1/README"
}

with_foreign_checker() {
  with_base_checkers "$1"
  printf 'neither\n' > "$1/bazel/checker.py"
}

with_untracked_file() {
  with_base_checkers "$1"
  printf 'notes\n' > "$1/notes.txt"
}

with_untracked_checker() {
  with_base_checkers "$1"
  printf 'neither commit has this checker file\n' > "$1/bazel/new-checker.py"
}

with_head_mode() {
  with_base_checkers "$1"
  chmod -x "$1/bazel/change-base.sh"
}

with_head_checker_kept() {
  with_base_checkers "$1"
  git -C "$1" checkout -q -- bazel/only_head.py
}

with_tracked_loop() {
  local loop=$'bazel/loop ##[warning]from a file name\n::warning::from a file name'
  with_base_checkers "$1"
  ln -s . "$1/$loop"
  git_fixture -C "$1" add -- "$loop"
  git_fixture -C "$1" commit -q -m loop
}

checks=()
start_check() {
  local name=$1 setup=$2
  shift 2
  checks+=("$name")
  (
    "$setup" "$work/$name"
    for assignment in LEGION_BASE_SHA="$base" BAZEL=true "$@"; do
      export "${assignment?}"
    done
    status=0
    bash "$work/$name/bazel/check-inventory.sh" > "$work/$name.log" 2>&1 || status=$?
    printf '%s\n' "$status" > "$work/$name.status"
  ) > "$work/$name.setup" 2>&1 &
}

start_check base-checkers with_base_checkers
start_check other-file with_other_file
start_check foreign-checker with_foreign_checker
start_check untracked with_untracked_file
start_check new-checker with_untracked_checker
start_check mode with_head_mode
start_check head-checker-kept with_head_checker_kept
start_check head head_checkout QUERY_CHANGES_CHECKER="$work/head.query"
start_check mismatch with_base_checkers QUERY_NEEDS_MATCHING_CHECKER=1
start_check changed-by-query with_base_checkers QUERY_CHANGES_CHECKER="$work/changed-by-query.query"
start_check added-by-query with_base_checkers QUERY_ADDS_CHECKERS="$work/added-by-query.query"
start_check head-added-by-query head_checkout QUERY_ADDS_CHECKERS="$work/head-added-by-query.query"
start_check tracked-loop with_tracked_loop
start_check leaves with_base_checkers INVENTORY_LEAVES=left.txt
start_check leaves-early with_base_checkers INVENTORY_LEAVES="$work/leaves-early/left.txt"
wait

has_line() {
  local line
  while IFS= read -r line; do
    if [[ $line == "$2" ]]; then
      echo true
      return
    fi
  done <<< "$1"
  echo false
}

has_match() {
  local line
  while IFS= read -r line; do
    if [[ $line =~ $2 ]]; then
      echo true
      return
    fi
  done <<< "$1"
  echo false
}

load() {
  local line
  status="none: the setup failed: $(< "$work/$1.setup")"
  [[ ! -f $work/$1.status ]] || status=$(< "$work/$1.status")
  output=
  [[ ! -f $work/$1.log ]] || output=$(< "$work/$1.log")
  candidate_runs=0
  arguments=
  while IFS= read -r line; do
    if [[ $line == arguments:* ]]; then
      candidate_runs=$((candidate_runs + 1))
      arguments=${line#arguments:}
    fi
  done <<< "$output"
}

matches() { [[ $1 =~ $2 ]] && echo true || echo false; }

reused() {
  check "$1: the check exits 0 (exit $status)" "$(is "$status" 0)"
  check "$1: the candidate tree is checked once" "$(is "$candidate_runs" 1)"
  check "$1: the candidate run gets --rules and --base-rules (arguments:$arguments)" \
    "$(matches "$arguments" '^ --rules [^ ]+/candidate\.rules --base-rules [^ ]+/comparison\.rules$')"
  check "$1: --rules is the graph of the head tree with the checker files of $2" \
    "$(has_match "$output" "^rules: rules of .*/head-tree with checker $2\$")"
  check "$1: --base-rules is the graph captured from the base" \
    "$(has_match "$output" '^base rules: rules of .*/base-tree with checker base$')"
  check "$1: the candidate run uses the checker of $2" "$(has_line "$output" "checker: $2")"
}

queried() {
  check "$1: the check exits 0 (exit $status)" "$(is "$status" 0)"
  check "$1: the candidate tree is checked once" "$(is "$candidate_runs" 1)"
  check "$1: the candidate run gets no rule graph (arguments:$arguments)" "$(is "$arguments" '')"
  check "$1: the log names the case" "$(has_line "$output" "test inventory: the candidate run queries the rule graphs again ($2)")"
}

query_changed_head_tree() {
  if [[ -f $work/$1.query ]]; then
    has_match "$(< "$work/$1.query")" '/head-tree$'
  else
    echo false
  fi
}

changed_checker_ran() { has_match "$output" 'the query changed this checker'; }

refused_added_checkers() {
  check "$1 fails the check (exit $status)" "$(is "$status" 1)"
  check "$1: the query added the files to the head tree" "$(query_changed_head_tree "$2")"
  check "$1: the replay does not run" \
    "$(is "$(has_match "$output" '^::group::Test inventory on the candidate tree using the base checker')" false)"
  check "$1: the candidate tree is not checked" "$(is "$candidate_runs" 0)"
  check "$1: the comparison is UNKNOWN and names each added file" \
    "$(has_line "$output" '::error::The checker of the change base: the query of the candidate tree changed its checker files (it added bazel/__pycache__/json.cpython-311.pyc bazel/go/__init__.py bazel/json.py bazel/shlex/__init__.py); comparison UNKNOWN.')"
}

not_head="the checkout is not $head, with or without the checker files of $base"

load base-checkers
reused "the head with the base's checker files" base
check "the head with the base's checker files: the log names the case" \
  "$(has_line "$output" "test inventory: the candidate run reuses the captured rule graphs (its checker files are $base's)")"

load other-file
queried "the head with the base's checker files and another changed file" "$not_head"

load foreign-checker
queried "the head with a checker file that is not the base's" "$not_head"

load untracked
queried "the head with the base's checker files and an untracked file" "$not_head"

load new-checker
queried "the head with the base's checker files and an untracked checker file that neither commit has" "$not_head"

load mode
queried "the head with the base's checker bytes in another mode" "$not_head"

load head-checker-kept
queried "the head with the base's checker files and a checker file that the base lacks" "$not_head"

load head
reused "the head itself" head
check "the head itself: the log names the case" \
  "$(has_line "$output" "test inventory: the candidate run reuses the captured rule graphs (the checkout is $head)")"
check "the head itself: its query changed the checker file of the head tree" "$(query_changed_head_tree head)"
check "the head itself: the replay runs the base's checker bytes, not the changed file" \
  "$(is "$(changed_checker_ran)" false)"

load mismatch
check "a head tree whose query fails with the base's checker files fails the check (exit $status)" "$(is "$status" 1)"
check "a head tree whose query fails with the base's checker files: the candidate tree is not checked" \
  "$(is "$candidate_runs" 0)"
check "a head tree whose query fails with the base's checker files: the query of the head tree ran with them" \
  "$(has_match "$output" '^the query of .*/head-tree fails: bazel/checker\.py is base, README is head$')"
check "a head tree whose query fails with the base's checker files: the comparison is UNKNOWN" \
  "$(has_line "$output" '::error::The checker of the change base: could not capture the candidate and comparison rule graphs; comparison UNKNOWN.')"

load changed-by-query
check "a head tree whose query changes the base's checker files fails the check (exit $status)" "$(is "$status" 1)"
check "a head tree whose query changes the base's checker files: the query changed the checker file" \
  "$(query_changed_head_tree changed-by-query)"
check "a head tree whose query changes the base's checker files: the changed checker does not run" \
  "$(is "$(changed_checker_ran)" false)"
check "a head tree whose query changes the base's checker files: the candidate tree is not checked" \
  "$(is "$candidate_runs" 0)"
check "a head tree whose query changes the base's checker files: the comparison is UNKNOWN" \
  "$(has_line "$output" '::error::The checker of the change base: the query of the candidate tree changed its checker files; comparison UNKNOWN.')"

load added-by-query
refused_added_checkers "a head tree whose query adds checker files to the base's" added-by-query

load head-added-by-query
refused_added_checkers "the head whose query adds checker files" head-added-by-query

load tracked-loop
check "a head with a symlink loop under bazel/ fails the check (exit $status)" "$(is "$status" 1)"
check "a head with a symlink loop under bazel/: the candidate tree is not checked" "$(is "$candidate_runs" 0)"
check "a head with a symlink loop under bazel/: no workflow command from its name reaches the output" \
  "$(is "$(has_match "$output" '##\[|::warning::')" false)"
check "a head with a symlink loop under bazel/: the comparison is UNKNOWN" \
  "$(has_line "$output" '::error::The checker of the change base: could not list the files under bazel/ in the candidate tree; comparison UNKNOWN.')"

load leaves
check "a candidate that changes during its run fails the check (exit $status)" "$(is "$status" 1)"
check "a candidate that changes during its run is named" \
  "$(has_line "$output" '::error::The candidate changed during inventory. Run the check again.')"

load leaves-early
queried "a candidate that changes during the replay" "the checkout changed during the replay"

if ((FAIL > 0)); then
  for name in "${checks[@]}"; do
    printf '\n--- %s\n' "$name"
    load "$name"
    while IFS= read -r line; do
      line=${line//"##["/"##%5B"}
      printf '| %s\n' "$line"
    done <<< "exit $status"$'\n'"$output"
  done
fi
summary "check-inventory.sh's reuse of the captured rule graphs"
