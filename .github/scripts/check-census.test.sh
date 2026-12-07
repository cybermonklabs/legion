#!/usr/bin/env bash
# Tests for `check-census.sh`, each case on real Git in a miniature repository of its own. A clean
# tree passes. Each refusal fails and names what it refuses: a path whose quality-class is
# unspecified, unset, set, or an empty value; a tracked .gitattributes outside the root; a line
# that leaves the class with no value (-quality-class, !quality-class, a bare quality-class,
# quality-class=); a declared value the list lacks, a later line's override of it aside; a listed
# value that no line declares; and a declared set with no value. The list is the declared set at
# MISE_AFFECTED_BASE, and at HEAD where that is unset or empty; a base commit the clone lacks, and
# a base whose .gitattributes blob a partial clone lacks, fail as a missing preparation, and the
# second fetches nothing, though a plain git there fetches the blob. Where ARCHITECTURE.md has a
# File classes heading, the list is its table: a table that holds every declared value passes with
# no base read, one that lacks a value and holds another fails naming both, and a heading with no
# table, a table with no body row and a first cell that is not one code span fail; a File classes
# line inside a fenced code block is no heading.
#
# Each fixture copies the real script to its own .github/scripts, untracked, so the script under
# test is the file CI runs and resolves its root from its own path.
#
# Run from anywhere: .github/scripts/check-census.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail

# The fixtures are judged on git's defaults wherever the harness runs: every git variable the
# environment sets goes before any git runs, and git reads no configuration file of the machine
# or of the user; a Legion pod sets configuration through GIT_CONFIG_COUNT, and GIT_DIR would point
# every case at another repository. The base each case gives is the case's own.
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
unset MISE_AFFECTED_BASE
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-census.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GIT_CEILING_DIRECTORIES=$work

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

command -v git > /dev/null || { echo "  FAIL: git is required" >&2; exit 1; }

git_fixture() { git -c user.name='CI test' -c user.email=ci-test@example.com "$@"; }

# fixture <name>: a repository whose one commit holds a .gitattributes of four classes (config,
# shell, text, and jq, which no path takes) and a file of each of the first three; prints its root.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts"
  cp "$check_script" "$root/.github/scripts/check-census.sh"
  git_fixture init -q -b main "$root"
  printf '/.github/scripts/\n' >> "$root/.git/info/exclude"
  cat > "$root/.gitattributes" << 'ATTRIBUTES'
# quality-class in a comment is no line of the census
.gitattributes quality-class=config
*.sh quality-class=shell
*.txt quality-class=text
*.jq quality-class=jq
ATTRIBUTES
  printf 'echo\n' > "$root/a.sh"
  printf 'notes\n' > "$root/notes.txt"
  git_fixture -C "$root" add .
  git_fixture -C "$root" commit -q -m base
  echo "$root"
}

# commit <root> <message>: commits every change of the work tree.
commit() {
  git_fixture -C "$1" add -A
  git_fixture -C "$1" commit -q -m "$2"
}

# run_census <root> [<base>]: runs the script in <root> with MISE_AFFECTED_BASE unset, or set to
# <base> (empty included); sets out (stdout and stderr) and status.
run_census() {
  set +e
  if [ "$#" -ge 2 ]; then
    out=$(cd "$1" && MISE_AFFECTED_BASE=$2 .github/scripts/check-census.sh 2>&1)
  else
    out=$(cd "$1" && .github/scripts/check-census.sh 2>&1)
  fi
  status=$?
  set -e
}

# table <root> <first cell>...: writes ARCHITECTURE.md with a File classes table of those rows.
table() {
  local root=$1 cell
  shift
  {
    printf '# Architecture\n\n## File classes\n\nEach class value, with its tools.\n\n| Class | Tools |\n| --- | --- |\n'
    for cell in ${1+"$@"}; do
      printf '| %s | a tool |\n' "$cell"
    done
    printf '\n## Standards\n\nText.\n'
  } > "$root/ARCHITECTURE.md"
}

# refused <number> <file>: the start of the script's refusal of that line of that file, as a
# pattern. The number goes in through printf, so no line of this harness spells a path beside a
# line number, which .github/scripts/ci_citations.py refuses as a citation of a line.
refused() { printf '^check-census: %s line %s: ' "$2" "$1"; }

# the_table <number>: the script's name of the class table whose heading is that line.
the_table() { printf 'the class table of ARCHITECTURE.md (its File classes heading, line %s)' "$1"; }

# A fenced code block's fence, three backticks, which no line here spells, since a code span of
# this file is read as a citation.
fence=$(printf '\140\140\140')

echo "case: a clean tree passes, with HEAD's declared set as the list when no base is given"
root=$(fixture clean)
run_census "$root"
check "exits 0" "$(is "$status" 0)"
check "says what it read and names the list" \
  "$(contains "$out" '^check-census: 3 tracked paths each have a class value, and .gitattributes declares the 4 class values of the declared set of .gitattributes at HEAD (MISE_AFFECTED_BASE is unset or empty)$')"

echo "case: each path whose quality-class is unspecified, unset, set or empty is named"
root=$(fixture no-value)
cat >> "$root/.gitattributes" << 'ATTRIBUTES'
unset.txt -quality-class
set.txt quality-class
empty.txt quality-class=
ATTRIBUTES
touch "$root/LICENSE" "$root/unset.txt" "$root/set.txt" "$root/empty.txt"
commit "$root" "paths with no class value"
run_census "$root"
check "fails" "$(is "$status" 1)"
check "names the unspecified path" "$(contains "$out" '^check-census: LICENSE: its quality-class is unspecified;')"
check "names the unset path" "$(contains "$out" '^check-census: unset.txt: its quality-class is unset;')"
check "names the set path" "$(contains "$out" '^check-census: set.txt: its quality-class is set;')"
check "names the path with an empty value" "$(contains "$out" '^check-census: empty.txt: its quality-class is an empty value;')"
check "names no path that has a class" "$(is "$(grep -c ': its quality-class is' <<< "$out")" 4)"

echo "case: a !quality-class line leaves its path unspecified, and the line is named"
root=$(fixture bang)
printf 'bang.txt !quality-class\n' >> "$root/.gitattributes"
touch "$root/bang.txt"
commit "$root" "a ! line"
run_census "$root"
check "fails" "$(is "$status" 1)"
check "names the path" "$(contains "$out" '^check-census: bang.txt: its quality-class is unspecified;')"
check "names the line" "$(contains "$out" "$(refused 6 .gitattributes)!quality-class leaves quality-class with no value;")"

echo "case: each line that leaves the class with no value is named by its line, a later line's value aside"
root=$(fixture tokens)
cat >> "$root/.gitattributes" << 'ATTRIBUTES'
a.txt -quality-class
b.txt text quality-class
c.txt quality-class=
a.txt quality-class=text
b.txt quality-class=text
c.txt quality-class=text
ATTRIBUTES
touch "$root/a.txt" "$root/b.txt" "$root/c.txt"
commit "$root" "tokens with no value"
run_census "$root"
check "fails" "$(is "$status" 1)"
check "names -quality-class" "$(contains "$out" "$(refused 6 .gitattributes)-quality-class leaves quality-class with no value;")"
check "names a bare quality-class after another field" "$(contains "$out" "$(refused 7 .gitattributes)quality-class leaves quality-class with no value;")"
check "names quality-class=" "$(contains "$out" "$(refused 8 .gitattributes)quality-class= leaves quality-class with no value;")"
check "names no path, since each has a class" "$(is "$(contains "$out" 'its quality-class is')" false)"
check "names no comment line" "$(is "$(contains "$out" "$(refused 1 .gitattributes)")" false)"

echo "case: a tracked .gitattributes outside the root is named"
root=$(fixture nested)
mkdir "$root/docs"
printf '*.md quality-class=text\n' > "$root/docs/.gitattributes"
commit "$root" "a nested .gitattributes"
run_census "$root"
check "fails" "$(is "$status" 1)"
check "names it" "$(contains "$out" '^check-census: docs/.gitattributes: a tracked .gitattributes outside the root;')"
check "does not name the root one" "$(is "$(grep -c 'outside the root' <<< "$out")" 1)"

echo "case: a declared value the base's list lacks is named with its line, though a later line overrides it"
root=$(fixture unknown)
base=$(git -C "$root" rev-parse HEAD)
printf 'planted.unknown quality-class=planted-unknown\nplanted.unknown quality-class=text\n' >> "$root/.gitattributes"
touch "$root/planted.unknown"
commit "$root" "a value the base lacks"
run_census "$root" "$base"
check "fails" "$(is "$status" 1)"
check "names the line and the value, and the base's list" \
  "$(contains "$out" "$(refused 6 .gitattributes)it declares the class value planted-unknown, which the declared set of .gitattributes at the base $base lacks$")"
check "names no path, since the path's class is text" "$(is "$(contains "$out" 'planted.unknown:')" false)"
run_census "$root"
check "passes with no base, since HEAD's set is the list" "$(is "$status" 0)"
run_census "$root" ""
check "passes with an empty MISE_AFFECTED_BASE, read as no base" "$(is "$status" 0)"
check "  and says it read HEAD's set" "$(contains "$out" 'at HEAD (MISE_AFFECTED_BASE is unset or empty)$')"

echo "case: a listed value that no line declares is named"
root=$(fixture unlisted)
base=$(git -C "$root" rev-parse HEAD)
grep -v 'quality-class=jq' "$root/.gitattributes" > "$work/unlisted.attributes"
cp "$work/unlisted.attributes" "$root/.gitattributes"
commit "$root" "jq declared no more"
run_census "$root" "$base"
check "fails" "$(is "$status" 1)"
check "names the value" \
  "$(contains "$out" "^check-census: the declared set of .gitattributes at the base $base holds the class value jq, which no line of .gitattributes declares$")"

echo "case: a declared set with no value is UNKNOWN"
root=$(fixture none-declared)
printf '# no class\n' > "$root/.gitattributes"
commit "$root" "no class"
run_census "$root"
check "exits 2" "$(is "$status" 2)"
check "says the census reads no class" "$(contains "$out" '^check-census: UNKNOWN: the root .gitattributes declares no class value')"

echo "case: a base commit the clone lacks fails as a missing preparation"
root=$(fixture no-base)
missing=0123456789abcdef0123456789abcdef01234567
run_census "$root" "$missing"
check "exits 2" "$(is "$status" 2)"
check "names the commit and the missing preparation" \
  "$(contains "$out" "the commit $missing is not in this clone\. This task fetches nothing (GIT_NO_LAZY_FETCH=1), so this is a missing preparation")"

# The lint job fetches its base with --filter=blob:none, so the clone holds the base's trees and
# not its blobs; the preparation brings the base's .gitattributes in. Where it did not, the census
# must fail naming the object, and fetch nothing: Git would fetch it from the promisor otherwise.
echo "case: a base whose .gitattributes blob a partial clone lacks fails as a missing preparation, and fetches nothing"
origin=$(fixture origin)
base=$(git -C "$origin" rev-parse HEAD)
printf 'more.txt quality-class=text\n' >> "$origin/.gitattributes"
commit "$origin" "a second .gitattributes"
git -C "$origin" config uploadpack.allowFilter true
root="$work/partial"
git_fixture clone -q --filter=blob:none "file://$origin" "$root"
mkdir -p "$root/.github/scripts"
cp "$check_script" "$root/.github/scripts/check-census.sh"
printf '/.github/scripts/\n' >> "$root/.git/info/exclude"
holds_blob() { GIT_NO_LAZY_FETCH=1 git -C "$root" cat-file -e "$base:.gitattributes" 2> /dev/null && echo true || echo false; }
check "the clone lacks the base's blob before the run" "$(is "$(holds_blob)" false)"
run_census "$root" "$base"
check "exits 2" "$(is "$status" 2)"
check "names the object with git's own message" "$(contains "$out" "git cannot read $base:\.gitattributes: .*$base")"
check "says it is a missing preparation" "$(contains "$out" 'so this is a missing preparation')"
check "fetched nothing" "$(is "$(holds_blob)" false)"
git -C "$root" show "$base:.gitattributes" > /dev/null 2>&1 || true
check "a plain git show there fetches the blob (the control)" "$(is "$(holds_blob)" true)"

echo "case: the class table is the list where ARCHITECTURE.md has a File classes heading, and no base is read"
root=$(fixture table)
printf 'planted.unknown quality-class=planted-unknown\n' >> "$root/.gitattributes"
touch "$root/planted.unknown"
commit "$root" "a value the table lists"
table "$root" '`config`' '`shell`' '`text`' '`jq`' '`planted-unknown`'
run_census "$root" "$missing"
check "passes, though the base is missing and lacks the value" "$(is "$status" 0)"
check "names the table as the list" "$(contains "$out" "declares the 5 class values of $(the_table 3)$")"

echo "case: a table that lacks a declared value and holds a value no line declares fails naming both"
root=$(fixture table-differs)
table "$root" '`config`' '`shell`' '`text`' '`planted-row`'
run_census "$root"
check "fails" "$(is "$status" 1)"
check "names the declared value the table lacks, with its line" \
  "$(contains "$out" "$(refused 5 .gitattributes)it declares the class value jq, which $(the_table 3) lacks$")"
check "names the row no line declares" \
  "$(contains "$out" "^check-census: $(the_table 3) holds the class value planted-row, which no line of .gitattributes declares$")"

echo "case: a first cell that is not one code span fails naming its row"
root=$(fixture table-cell)
table "$root" '`config`' 'shell' '`text` `jq`' '`jq`'
run_census "$root"
check "fails" "$(is "$status" 1)"
check "names the row of a plain cell" "$(contains "$out" "$(refused 10 ARCHITECTURE.md)the first cell of this row of the File classes table is not one class value written as one code span: shell$")"
check "names the row of a cell of two code spans" "$(contains "$out" "$(refused 11 ARCHITECTURE.md)"'.*: `text` `jq`$')"
check "compares nothing with a table it could not read whole" "$(is "$(contains "$out" 'declares the class value')" false)"

echo "case: a File classes heading with no table under it before the next heading fails"
root=$(fixture no-table)
printf '### File classes\n\nNo table here.\n\n### Next\n\n| Class |\n| --- |\n| `shell` |\n' > "$root/ARCHITECTURE.md"
run_census "$root"
check "fails" "$(is "$status" 1)"
check "names the heading" "$(contains "$out" "$(refused 1 ARCHITECTURE.md)the File classes heading has no table under it before the next heading$")"

echo "case: a table with no body row fails"
root=$(fixture empty-table)
table "$root"
run_census "$root"
check "fails" "$(is "$status" 1)"
check "names the table" "$(contains "$out" "$(refused 7 ARCHITECTURE.md)the File classes table has no body row$")"

echo "case: a File classes line inside a fenced code block is no heading, so the base's set is the list"
root=$(fixture fenced)
printf '# Architecture\n\n%s\n## File classes\n%s\n' "$fence" "$fence" > "$root/ARCHITECTURE.md"
run_census "$root"
check "passes" "$(is "$status" 0)"
check "reads HEAD's set" "$(contains "$out" 'class values of the declared set of .gitattributes at HEAD')"

summary "check-census.sh"
