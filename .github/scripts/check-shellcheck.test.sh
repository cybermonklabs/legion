#!/usr/bin/env bash
# Tests for `check-shellcheck.sh`, each case on real Git in a miniature repository of its own and
# with a stand-in `shellcheck` first on PATH, which records each file it is given and exits by the
# file's name: 1 with a gcc-form finding for a name holding `finding`, 2 for `unreadable`, 4 for
# `status4`, and 0 for any other. So the cases hold which files the script selects and what it does
# with each status; ShellCheck's own findings are the lint job's (dispatch://INFRA-8352's
# Verification, c-shellcheck).
#
# Selection: with a base, the shell-class files the change adds or edits, and not one it deletes
# or a file of another class; the whole class where the change edits .gitattributes, mise.toml,
# mise.lock or .github/workflows/ci-job-lint.yaml; the whole class with no base and with an empty
# MISE_AFFECTED_BASE; a base the clone lacks refused, naming it, with no file read; and an empty
# shell class refused as UNKNOWN. Status: 0, 1, 2 and 4 are the script's own exit, the highest of
# several, each file of a status above 1 named and a file of status 1 not; and the count of files
# ShellCheck read is printed.
#
# Each fixture copies the real script to its own .github/scripts, untracked, so the script under
# test is the file CI runs and resolves its root from its own path.
#
# Run from anywhere: .github/scripts/check-shellcheck.test.sh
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
check_script="$script_dir/check-shellcheck.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GIT_CEILING_DIRECTORIES=$work

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

command -v git > /dev/null || { echo "  FAIL: git is required" >&2; exit 1; }

# The stand-in: it records its arguments, one line for each run, in $SHELLCHECK_CALLS.
mkdir "$work/bin"
cat > "$work/bin/shellcheck" << 'STANDIN'
#!/bin/sh
for file; do :; done
printf '%s\n' "$*" >> "$SHELLCHECK_CALLS"
case $file in
  *finding*) echo "$file:1:6: error: Use braces when expanding arrays, e.g. \${array[idx]} (or \${var}[.. to quiet). [SC1087]"; exit 1 ;;
  *unreadable*) echo "$file: $file: openBinaryFile: does not exist (No such file or directory)" >&2; exit 2 ;;
  *status4*) exit 4 ;;
esac
exit 0
STANDIN
chmod +x "$work/bin/shellcheck"
export PATH="$work/bin:$PATH"

git_fixture() { git -c user.name='CI test' -c user.email=ci-test@example.com "$@"; }

# fixture <name>: a repository whose one commit holds a .gitattributes that classes *.sh as shell
# and *.txt as text, a mise.toml, a mise.lock, a .github/workflows/ci-job-lint.yaml and the shell
# files a.sh and lib/b.sh; prints its root.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/lib"
  cp "$check_script" "$root/.github/scripts/check-shellcheck.sh"
  git_fixture init -q -b main "$root"
  printf '/.github/scripts/\n' >> "$root/.git/info/exclude"
  printf '* quality-class=config\n*.sh quality-class=shell\n*.txt quality-class=text\n' > "$root/.gitattributes"
  printf '[tools]\n' > "$root/mise.toml"
  printf '# lock\n' > "$root/mise.lock"
  printf 'name: lint\n' > "$root/.github/workflows/ci-job-lint.yaml"
  printf 'echo a\n' > "$root/a.sh"
  printf 'echo b\n' > "$root/lib/b.sh"
  git_fixture -C "$root" add .
  git_fixture -C "$root" commit -q -m base
  echo "$root"
}

# commit <root> <message>: commits every change of the work tree.
commit() {
  git_fixture -C "$1" add -A
  git_fixture -C "$1" commit -q -m "$2"
}

# run_check <root> [<base>]: runs the script in <root> with MISE_AFFECTED_BASE unset, or set to
# <base> (empty included); sets out (stdout and stderr), status, and given, the files the stand-in
# was given, sorted, one line each.
run_check() {
  export SHELLCHECK_CALLS="$work/calls"
  : > "$SHELLCHECK_CALLS"
  set +e
  if [ "$#" -ge 2 ]; then
    out=$(cd "$1" && MISE_AFFECTED_BASE=$2 .github/scripts/check-shellcheck.sh 2>&1)
  else
    out=$(cd "$1" && .github/scripts/check-shellcheck.sh 2>&1)
  fi
  status=$?
  set -e
  given=$(sed 's/^--norc --severity=error --format=gcc -- //' "$SHELLCHECK_CALLS" | sort)
}

echo "case: with no base, ShellCheck reads the whole shell class, with the gate's flags"
root=$(fixture no-base)
printf 'echo note\n' > "$root/notes.txt"
commit "$root" "a text file"
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "reads every shell file and no other" "$(is "$given" "$(printf 'a.sh\nlib/b.sh')")"
check "runs ShellCheck as the gate does, once for each file" \
  "$(is "$(grep -c -x -- '--norc --severity=error --format=gcc -- [^ ]*' "$SHELLCHECK_CALLS")" 2)"
check "says it reads the whole class" "$(contains "$out" '^check-shellcheck: ShellCheck reads 2 file(s): the whole shell class, since MISE_AFFECTED_BASE names no base$')"
check "prints the count it read" "$(contains "$out" '^check-shellcheck: ShellCheck read 2 file(s), and the highest status it exited with is 0$')"

echo "case: an empty MISE_AFFECTED_BASE is no base, so the whole class is read"
run_check "$root" ""
check "exits 0" "$(is "$status" 0)"
check "reads every shell file" "$(is "$given" "$(printf 'a.sh\nlib/b.sh')")"

echo "case: with a base, ShellCheck reads the shell files the change adds or edits, and not one it deletes or a text file"
root=$(fixture diff)
base=$(git -C "$root" rev-parse HEAD)
printf 'echo b2\n' >> "$root/lib/b.sh"
printf 'echo c\n' > "$root/c.sh"
git -C "$root" rm -q a.sh
printf 'echo $planted[1]\n' > "$root/planted-shell-finding.txt"
commit "$root" "edit b.sh, add c.sh and a text file, delete a.sh"
run_check "$root" "$base"
check "exits 0" "$(is "$status" 0)"
check "reads the edited and the added shell file alone" "$(is "$given" "$(printf 'c.sh\nlib/b.sh')")"
check "says it reads the change's files" \
  "$(contains "$out" "^check-shellcheck: ShellCheck reads 2 file(s): the shell-class files that the change from $base adds or edits$")"

echo "case: a change with no shell file reads none and passes"
root=$(fixture no-shell-change)
base=$(git -C "$root" rev-parse HEAD)
printf 'note\n' > "$root/notes.txt"
commit "$root" "a text file"
run_check "$root" "$base"
check "exits 0" "$(is "$status" 0)"
check "runs no ShellCheck" "$(is "$given" "")"
check "prints the count it read" "$(contains "$out" '^check-shellcheck: ShellCheck read 0 files$')"

for trigger in .gitattributes mise.toml mise.lock .github/workflows/ci-job-lint.yaml; do
  echo "case: a change to $trigger reads the whole shell class"
  root=$(fixture "sweep-$(basename "$trigger")")
  base=$(git -C "$root" rev-parse HEAD)
  printf '# edited\n' >> "$root/$trigger"
  printf 'echo c\n' > "$root/c.sh"
  commit "$root" "edit $trigger"
  run_check "$root" "$base"
  check "exits 0" "$(is "$status" 0)"
  check "reads every shell file" "$(is "$given" "$(printf 'a.sh\nc.sh\nlib/b.sh')")"
  check "names why" "$(contains "$out" "the whole shell class, since the change from $base edits $trigger$")"
done

echo "case: a base the clone lacks is refused, naming it, and nothing is read"
root=$(fixture missing-base)
missing=0123456789abcdef0123456789abcdef01234567
run_check "$root" "$missing"
check "exits 2" "$(is "$status" 2)"
check "names the base" "$(contains "$out" "^check-shellcheck: the base $missing (MISE_AFFECTED_BASE) is not a commit in this clone")"
check "runs no ShellCheck" "$(is "$given" "")"

echo "case: a shell class with no tracked file is UNKNOWN"
root=$(fixture empty-class)
printf '* quality-class=text\n' >> "$root/.gitattributes"
commit "$root" "every path text"
run_check "$root"
check "exits 2" "$(is "$status" 2)"
check "says the class is empty" "$(contains "$out" '^check-shellcheck: UNKNOWN: the shell class lists no tracked file')"
check "runs no ShellCheck" "$(is "$given" "")"

echo "case: ShellCheck's status 1 for a finding is the script's exit, and its finding is its own output"
root=$(fixture status1)
printf 'echo $planted[1]\n' > "$root/lib/finding.sh"
commit "$root" "a finding"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "keeps ShellCheck's own line" "$(contains "$out" '^lib/finding.sh:1:6: error: .*\[SC1087\]$')"
check "names no file as a ShellCheck error" "$(is "$(contains "$out" 'ShellCheck exited')" false)"
check "prints the count and the status" "$(contains "$out" '^check-shellcheck: ShellCheck read 3 file(s), and the highest status it exited with is 1$')"

echo "case: ShellCheck's status 2 for a file it cannot read is the script's exit, the file named"
root=$(fixture status2)
printf 'echo\n' > "$root/unreadable.sh"
commit "$root" "a file ShellCheck cannot read"
run_check "$root"
check "exits 2" "$(is "$status" 2)"
check "names the file" "$(contains "$out" '^check-shellcheck: ShellCheck exited 2 on unreadable.sh$')"

echo "case: the highest status is the exit: 4 beside 1 and 2, each file above 1 named"
root=$(fixture status4)
printf 'echo\n' > "$root/status4.sh"
printf 'echo\n' > "$root/unreadable.sh"
printf 'echo\n' > "$root/finding.sh"
commit "$root" "statuses 1, 2 and 4"
run_check "$root"
check "exits 4" "$(is "$status" 4)"
check "names the file of status 4" "$(contains "$out" '^check-shellcheck: ShellCheck exited 4 on status4.sh$')"
check "names the file of status 2" "$(contains "$out" '^check-shellcheck: ShellCheck exited 2 on unreadable.sh$')"
check "names no file of status 1" "$(is "$(contains "$out" 'ShellCheck exited 1')" false)"
check "reads every file" "$(is "$(grep -c . <<< "$given")" 5)"
check "prints the count and the status" "$(contains "$out" '^check-shellcheck: ShellCheck read 5 file(s), and the highest status it exited with is 4$')"

summary "check-shellcheck.sh"
