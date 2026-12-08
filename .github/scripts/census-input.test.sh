#!/usr/bin/env bash
# Tests for `census-input.sh`, the collector of check:census, each case on real Git in a
# miniature repository. The census rules have their own tests (rules/conftest/census, which
# `conftest verify` runs); this harness holds what the policy cannot see: that the document the
# collector hands Conftest is what Git holds. A collector that leaves the same tracked path out of
# both `paths` and `attrs` writes a consistent document the policy passes, and one that reads
# HEAD's .gitattributes as the base's writes one too.
#
# A stand-in `conftest` first on PATH records each call's arguments and copies the document that
# `conftest test` is given to the case's capture file; the cases read that file with jq and compare
# it with what each fixture was built to hold, so the policy itself is not run here.
#
# Cases: the complete tracked path list, with names holding a space, a newline and glob
# characters, each with Git's own effective value; a tracked nested .gitattributes; the base's
# .gitattributes where it differs from HEAD's; HEAD's with MISE_AFFECTED_BASE unset and empty; a
# base that does not exist and a failing `git check-attr`, each stopping with exit 2 and naming the
# command before Conftest runs.
#
# The fixture copies the real script to its own .github/scripts, untracked, so the script under
# test is the file CI runs and resolves its root from its own path. It uses no bash feature newer
# than the /bin/bash 3.2 of macOS.
#
# Run from anywhere: .github/scripts/census-input.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail

# The fixtures are judged on git's defaults wherever the harness runs: every git variable the
# environment sets goes before any git runs, and git reads no configuration file of the machine or
# of the user. The base each case gives is the case's own.
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
unset MISE_AFFECTED_BASE
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
collector="$script_dir/census-input.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GIT_CEILING_DIRECTORIES=$work

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

command -v git > /dev/null || { echo "  FAIL: git is required" >&2; exit 1; }
command -v jq > /dev/null || { echo "  FAIL: jq is required" >&2; exit 1; }
real_git=$(command -v git)

# The stand-in Conftest: one line of arguments per call in $CONFTEST_CALLS, and the document of a
# `conftest test` copied to $CENSUS_CAPTURE before the collector's own cleanup deletes it.
mkdir "$work/bin"
cat > "$work/bin/conftest" << 'STANDIN'
#!/bin/sh
printf '%s\n' "$*" >> "$CONFTEST_CALLS"
if [ "$1" = test ]; then
  for file; do :; done
  cp "$file" "$CENSUS_CAPTURE"
fi
exit 0
STANDIN
chmod +x "$work/bin/conftest"
export PATH="$work/bin:$PATH"

# A stand-in git for one case, first on PATH there: `git check-attr` fails, and every other command
# is the real git.
mkdir "$work/failing-check-attr"
cat > "$work/failing-check-attr/git" << STANDIN
#!/bin/sh
if [ "\$1" = check-attr ]; then
  echo "fatal: planted check-attr failure" >&2
  exit 128
fi
exec "$real_git" "\$@"
STANDIN
chmod +x "$work/failing-check-attr/git"

git_fixture() { git -c user.name='CI test' -c user.email=ci-test@example.com "$@"; }

BASE_ATTRIBUTES=$'* quality-class=config\n*.txt quality-class=text\n*.old quality-class=old\n'
HEAD_ATTRIBUTES=$'* quality-class=config\n*.txt quality-class=text\n*.md quality-class=markdown\n'
NESTED_ATTRIBUTES=$'guide.md quality-class=nested\n'
NEWLINE_NAME=$'with\nnewline.txt'

# The one fixture: a base commit with BASE_ATTRIBUTES and plain.txt, and HEAD, which changes the
# root .gitattributes and adds a nested one, a Markdown file under it, and three text files whose
# names hold a space, a newline and glob characters.
root="$work/repository"
mkdir -p "$root/.github/scripts" "$root/docs"
cp "$collector" "$root/.github/scripts/census-input.sh"
git_fixture init -q -b main "$root"
printf '/.github/scripts/\n' >> "$root/.git/info/exclude"
printf '%s' "$BASE_ATTRIBUTES" > "$root/.gitattributes"
printf 'plain\n' > "$root/plain.txt"
git_fixture -C "$root" add -A
git_fixture -C "$root" commit -q -m base
base=$(git -C "$root" rev-parse HEAD)
printf '%s' "$HEAD_ATTRIBUTES" > "$root/.gitattributes"
printf '%s' "$NESTED_ATTRIBUTES" > "$root/docs/.gitattributes"
printf '# guide\n' > "$root/docs/guide.md"
printf 'space\n' > "$root/with space.txt"
printf 'newline\n' > "$root/$NEWLINE_NAME"
printf 'glob\n' > "$root/with[*]?.txt"
git_fixture -C "$root" add -A
git_fixture -C "$root" commit -q -m head

# run_collector [<base>]: runs the collector with MISE_AFFECTED_BASE unset, or set to <base> (empty
# included); sets out (stdout and stderr), status, capture (the document Conftest was given, absent
# where `conftest test` never ran) and calls (the stand-in's argument lines).
runs=0
run_collector() {
  runs=$((runs + 1))
  capture="$work/capture-$runs.json"
  calls="$work/calls-$runs"
  : > "$calls"
  set +e
  if [ "$#" -ge 1 ]; then
    out=$(cd "$root" && CENSUS_CAPTURE=$capture CONFTEST_CALLS=$calls MISE_AFFECTED_BASE=$1 .github/scripts/census-input.sh 2>&1)
  else
    out=$(cd "$root" && CENSUS_CAPTURE=$capture CONFTEST_CALLS=$calls .github/scripts/census-input.sh 2>&1)
  fi
  status=$?
  set -e
}

# document <jq filter> [<positional argument>...]: true where the captured document satisfies the
# filter, which reads the arguments as $ARGS.positional.
document() {
  local filter=$1
  shift
  [ -f "$capture" ] || { echo false; return; }
  jq -e --args "$filter" "$@" < "$capture" > /dev/null && echo true || echo false
}

# NUL records of one key, its last NUL taken off; a key that does not end in a NUL reads as null.
RECORDS='def records(key): if (.[key] | endswith("\u0000")) then (.[key] | rtrimstr("\u0000") | split("\u0000")) else null end;'

echo "case: the complete tracked path list, each path with Git's own effective value"
run_collector "$base"
check "exits 0 with the stand-in Conftest" "$(is "$status" 0)"
check "hands Conftest a document" "$(is "$(document 'type == "object"')" true)"
check "lists every tracked path, a space, a newline and glob characters among them" \
  "$(document "$RECORDS"'(records("paths") | sort) == ($ARGS.positional | sort)' \
    .gitattributes docs/.gitattributes docs/guide.md plain.txt "with space.txt" "$NEWLINE_NAME" "with[*]?.txt")"
check "gives each tracked path once, with quality-class and Git's value, the nested file's among them" \
  "$(document "$RECORDS"'([records("attrs") | range(0; length; 3) as $i | .[$i:$i + 3]] | sort)
      == ([$ARGS.positional | range(0; length; 2) as $i | [.[$i], "quality-class", .[$i + 1]]] | sort)' \
    .gitattributes config docs/.gitattributes config docs/guide.md nested plain.txt text \
    "with space.txt" text "$NEWLINE_NAME" text "with[*]?.txt" text)"
check "lists the tracked nested .gitattributes" "$(document '.nested == "docs/.gitattributes\u0000"')"
check "holds the root .gitattributes as the work tree has it" \
  "$(document '.gitattributes == $ARGS.positional[0]' "$HEAD_ATTRIBUTES")"
check "holds the base's .gitattributes, which differs from HEAD's" \
  "$(document '.base_gitattributes == $ARGS.positional[0] and .base_ref == $ARGS.positional[1]' "$BASE_ATTRIBUTES" "$base")"

echo "case: with MISE_AFFECTED_BASE unset, the base is HEAD"
run_collector
check "exits 0" "$(is "$status" 0)"
check "holds HEAD's .gitattributes as the base's, named HEAD" \
  "$(document '.base_gitattributes == $ARGS.positional[0] and .base_ref == "HEAD"' "$HEAD_ATTRIBUTES")"
check "still lists every tracked path" "$(document "$RECORDS"'records("paths") | length == 7')"

echo "case: with MISE_AFFECTED_BASE empty, the base is HEAD"
run_collector ""
check "exits 0" "$(is "$status" 0)"
check "holds HEAD's .gitattributes as the base's, named HEAD" \
  "$(document '.base_gitattributes == $ARGS.positional[0] and .base_ref == "HEAD"' "$HEAD_ATTRIBUTES")"

echo "case: a base that does not exist stops the run, naming git show and its object"
run_collector no-such-base
check "exits 2" "$(is "$status" 2)"
check "names the command and its object" \
  "$(contains "$out" '^check:census: preparation error: git show no-such-base:.gitattributes failed')"
check "runs no Conftest" "$(is "$(wc -l < "$calls" | tr -d ' ')" 0)"
check "hands Conftest no document" "$(is "$([ -e "$capture" ] && echo present || echo absent)" absent)"

echo "case: a failing git check-attr stops the run, naming the command"
PATH="$work/failing-check-attr:$PATH" run_collector "$base"
check "exits 2" "$(is "$status" 2)"
check "names the command" \
  "$(contains "$out" '^check:census: preparation error: git check-attr -z --stdin quality-class failed')"
check "runs no Conftest" "$(is "$(wc -l < "$calls" | tr -d ' ')" 0)"
check "hands Conftest no document" "$(is "$([ -e "$capture" ] && echo present || echo absent)" absent)"

summary "census-input.sh"
