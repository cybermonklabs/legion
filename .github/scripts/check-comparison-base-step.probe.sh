#!/usr/bin/env bash
# Every case the reviewer used to make the guard report clean on a broken step, plus the two
# historical faults and the clean tree. Each line says what the guard must do and what it did.
set -uo pipefail
GUARD=$1
CLONE=/home/sami/src/legion
WORK=$(mktemp -d)
trap 'rm -rf -- "$WORK"' EXIT

make_tree() { # $1 dir, $2 commit-or-worktree source
  mkdir -p "$1/.github/workflows"
  for f in ci.yaml main-cache.yaml; do
    if [ -d "$2" ]; then cp "$2/.github/workflows/$f" "$1/.github/workflows/$f"
    else git -C "$CLONE" show "$2:.github/workflows/$f" > "$1/.github/workflows/$f"; fi
  done
}

run() { "$GUARD" "$1" > "$1/out" 2>&1; echo $?; }

fail=0
check() { # $1 label, $2 want(0|1), $3 tree
  got=$(run "$3")
  if [ "$got" = "$2" ]; then printf 'ok    %-52s exit %s\n' "$1" "$got"
  else printf 'BLIND %-52s exit %s, wanted %s\n' "$1" "$got" "$2"; sed 's/^/        /' "$3/out" | head -3; fail=1; fi
}

# The two ends: the commit that carried both faults, and main as it stands now. The clean tree
# comes from origin/main rather than from the worktree: the worktree was branched before #14215
# landed, so its own ci.yaml still holds the faults, and using it once made this probe read a
# correct refusal as a blind spot.
make_tree "$WORK/broken" 00177825bc8cf
check "the commit with both faults" 1 "$WORK/broken"
make_tree "$WORK/clean" origin/main
check "main as it stands now" 0 "$WORK/clean"

# Each hole the reviewer found, injected into the clean tree one at a time.
inject() { # $1 name, $2 sed program over ci.yaml
  rm -rf "$WORK/$1"; make_tree "$WORK/$1" origin/main
  sed -i "$2" "$WORK/$1/.github/workflows/ci.yaml"
}

# The duplicate `env:` key is actionlint's finding, not this check's: the repository's own
# //:workflow_lint reports it on the same commit. Proved separately, not probed here.

inject singleindouble '0,/^          set -euo pipefail$/s//          set -euo pipefail\n          : "'"'"'$PR_REVIEW_MISSING'"'"'"/'
check "a name inside single quotes inside double quotes" 1 "$WORK/singleindouble"

inject lengthform '0,/^          set -euo pipefail$/s//          set -euo pipefail\n          : "${#PR_REVIEW_MISSING}"/'
check "a name read as \${#NAME}" 1 "$WORK/lengthform"

inject prefixassign '0,/^          set -euo pipefail$/s//          set -euo pipefail\n          PR_REVIEW_MISSING=fixture true\n          : "$PR_REVIEW_MISSING"/'
check "a one-command prefix assignment, not a definition" 1 "$WORK/prefixassign"

inject assigninstring '0,/^          set -euo pipefail$/s//          set -euo pipefail\n          : "if PR_REVIEW_MISSING=fixture"\n          : "$PR_REVIEW_MISSING"/'
check "an assignment that is only text inside a string" 1 "$WORK/assigninstring"

inject renamed 's/^      - name: Find the comparison base$/      - name: Find the base/'
check "the step renamed in one file, so one copy is unread" 1 "$WORK/renamed"

# The second reviewer's four cases: each made an earlier revision report clean on a broken step.
inject tmpdir '0,/^          set -euo pipefail$/s//          set -euo pipefail\n          : "$TMPDIR"/'
check "a read of TMPDIR, which Actions does not set" 1 "$WORK/tmpdir"

inject expr '0,/^          set -euo pipefail$/s//          set -euo pipefail\n          : "${{ '"'"'$PR_REVIEW_MISSING'"'"' }}"/'
check "a name a GitHub expression emits into the shell" 1 "$WORK/expr"

inject disable '0,/^          set -euo pipefail$/s//          set -euo pipefail\n          # shellcheck disable=SC2154\n          : "$PR_REVIEW_MISSING"/'
check "a shellcheck disable directive silencing the check" 1 "$WORK/disable"

inject unparsable '0,/^          set -euo pipefail$/s//          set -euo pipefail\n          if true; then\n          : "$PR_REVIEW_MISSING"/'
check "a script shellcheck cannot parse" 1 "$WORK/unparsable"

# The third round's cases.
inject inlinedisable '0,/^          set -euo pipefail$/s//          set -euo pipefail\n          :; # shellcheck disable=SC2154\n          : "$PR_REVIEW_MISSING"/'
check "a shellcheck directive inline after a command" 1 "$WORK/inlinedisable"

rm -rf "$WORK/quiet"; make_tree "$WORK/quiet" origin/main
sed -i '0,/^          set -euo pipefail$/s//          set -euo pipefail\n          : "$PR_REVIEW_MISSING"/' "$WORK/quiet/.github/workflows/ci.yaml"
got=$(SHELLCHECK_OPTS=--format=quiet "$GUARD" "$WORK/quiet" > "$WORK/quiet/out" 2>&1; echo $?)
if [ "$got" = 1 ]; then printf 'ok    %-52s exit %s\n' "SHELLCHECK_OPTS cannot silence the instrument" "$got"
else printf 'BLIND %-52s exit %s, wanted 1\n' "SHELLCHECK_OPTS cannot silence the instrument" "$got"; sed 's/^/        /' "$WORK/quiet/out" | head -3; fail=1; fi

inject eventonly '0,/^          set -euo pipefail$/s//          set -euo pipefail\n          : "$GITHUB_BASE_REF"/'
check "a name set for pull_request events only" 1 "$WORK/eventonly"

# The false positives that must stay quiet: a name genuinely assigned before it is read, and a
# name really inside single quotes, which the shell does not expand. Note the difference from the
# case above: `"'$X'"` expands X, `'$X'` does not.
inject genuine '0,/^          set -euo pipefail$/s//          set -euo pipefail\n          PR_REVIEW_PRESENT=fixture\n          : "$PR_REVIEW_PRESENT"\n          : '"'"'$PR_REVIEW_LITERAL'"'"'/'
check "a real assignment and a single-quoted name stay quiet" 0 "$WORK/genuine"
exit $fail
