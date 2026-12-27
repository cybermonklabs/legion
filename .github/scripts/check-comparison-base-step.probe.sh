#!/usr/bin/env bash
# Use the current workflow for both the clean run and injected faults so the probe
# also fails if the comparison step moves or its test input disappears.
set -uo pipefail
GUARD=${1:?usage: $0 <path to check-comparison-base-step.sh> [repository root]}
ROOT=${2:-.}
BROKEN=$ROOT/.github/scripts/testdata/comparison-base-step/pr13945
WORK=$(mktemp -d)
trap 'rm -rf -- "$WORK"' EXIT

copy() {
  mkdir -p "$1/.github/workflows" && cp "$2/ci.yaml" "$1/.github/workflows/ci.yaml" || exit 1
}

fail=0
# A failing input must produce the expected diagnostic; an unrelated error is not a pass.
check() { # $1 label, $2 the exit status it must produce, $3 tree, $4 text the output must hold
  "$GUARD" "$3" > "$3/out" 2>&1
  got=$?
  if [ "$got" != "$2" ]; then
    printf 'BLIND %-52s exit %s, wanted %s\n' "$1" "$got" "$2"
    sed 's/^/        /' "$3/out" | head -3
    fail=1
  elif [ -n "${4:-}" ] && ! grep -qF -- "$4" "$3/out"; then
    printf 'WRONG %-52s exit %s for another reason: no %s\n' "$1" "$got" "$4"
    sed 's/^/        /' "$3/out" | head -3
    fail=1
  else
    printf 'ok    %-52s exit %s\n' "$1" "$got"
  fi
}

inject() { # $1 case name, $2 sed program over that case's ci.yaml
  rm -rf -- "${WORK:?}/$1"
  copy "$WORK/$1" "$ROOT/.github/workflows"
  if ! sed -i "$2" "$WORK/$1/.github/workflows/ci.yaml"; then
    printf 'BROKEN %-51s its sed program did not run, so it tested nothing\n' "$1"
    fail=1
    return 1
  fi
  if cmp -s "$WORK/$1/.github/workflows/ci.yaml" "$ROOT/.github/workflows/ci.yaml"; then
    printf 'BROKEN %-51s its sed program changed nothing, so it tested nothing\n' "$1"
    fail=1
    return 1
  fi
}

add() { # $1 case name, $2 lines to add
  inject "$1" "0,/^          set -euo pipefail\$/s//          set -euo pipefail\\n$2/"
}

copy "$WORK/broken" "$BROKEN"
check "historical missing PR_BASE binding" 1 "$WORK/broken" 'PR_BASE is referenced'
copy "$WORK/clean" "$ROOT/.github/workflows"
check "current workflow" 0 "$WORK/clean"

add singleindouble '          : "'"'"'$PR_REVIEW_MISSING'"'"'"'
check "a name inside single quotes inside double quotes" 1 "$WORK/singleindouble" 'PR_REVIEW_MISSING is referenced'
add lengthform '          : "${#PR_REVIEW_MISSING}"'
check "a name read as \${#NAME}" 1 "$WORK/lengthform" 'PR_REVIEW_MISSING is referenced'
add prefixassign '          PR_REVIEW_MISSING=fixture true\n          : "$PR_REVIEW_MISSING"'
check "a one-command prefix assignment, not a definition" 1 "$WORK/prefixassign" 'PR_REVIEW_MISSING is referenced'
add assigninstring '          : "if PR_REVIEW_MISSING=fixture"\n          : "$PR_REVIEW_MISSING"'
check "an assignment that is only text inside a string" 1 "$WORK/assigninstring" 'PR_REVIEW_MISSING is referenced'

inject renamed 's/^      - name: Find the comparison base$/      - name: Find the base/'
check "a renamed comparison step leaves no inspected step" 1 "$WORK/renamed" 'holds 0 steps'

add tmpdir '          : "$TMPDIR"'
check "a read of TMPDIR, which Actions does not set" 1 "$WORK/tmpdir" 'TMPDIR'
add expr '          : "${{ '"'"'$PR_REVIEW_MISSING'"'"' }}"'
check "a name a GitHub expression emits into the shell" 1 "$WORK/expr" 'substitution'
add disable '          # shellcheck disable=SC2154\n          : "$PR_REVIEW_MISSING"'
check "a shellcheck disable directive silencing the check" 1 "$WORK/disable" 'directive'
add unparsable '          if true; then\n          : "$PR_REVIEW_MISSING"'
check "a script shellcheck cannot parse" 1 "$WORK/unparsable" 'SC10'

add inlinedisable '          :; # shellcheck disable=SC2154\n          : "$PR_REVIEW_MISSING"'
check "a shellcheck directive inline after a command" 1 "$WORK/inlinedisable" 'directive'
add eventonly '          : "$GITHUB_BASE_REF"'
check "a name set for pull_request events only" 1 "$WORK/eventonly" 'GITHUB_BASE_REF is referenced'

add quiet '          : "$PR_REVIEW_MISSING"'
SHELLCHECK_OPTS=--format=quiet check "SHELLCHECK_OPTS cannot silence the instrument" 1 "$WORK/quiet" \
  'PR_REVIEW_MISSING is referenced'

inject duplicate "s/^      - name: Find the comparison base$/      - name: Find the comparison base\\n        run: 'true'\\n      - name: Find the comparison base/"
check "two comparison steps are refused" 1 "$WORK/duplicate" 'holds 2 steps'

# A missing workflow must not satisfy the controls that expect a checked step to fail.
mkdir -p "$WORK/nofixture/.github/workflows"
check "a workflow file that is missing" 2 "$WORK/nofixture" 'cannot be read'

mkdir -p "$WORK/emptyfixture/.github/workflows"
: > "$WORK/emptyfixture/.github/workflows/ci.yaml"
check "a workflow file that is empty" 2 "$WORK/emptyfixture" 'no YAML mapping'

# Keep the documented limits under test so a change to ShellCheck cannot date the explanation.
add limitdisplay '          : "$DISPLAY"'
check "known limit: a name ShellCheck assumes, unlisted" 0 "$WORK/limitdisplay"
add limittmpdir '          : "$((TMPDIR + 0))"'
check "known limit: TMPDIR read in arithmetic" 0 "$WORK/limittmpdir"
add limitquoted "          : '\$TMPDIR'"
check "known limit: a single-quoted assumed name is refused" 1 "$WORK/limitquoted" 'TMPDIR'

add genuine '          PR_REVIEW_PRESENT=fixture\n          : "$PR_REVIEW_PRESENT"\n          : '"'"'$PR_REVIEW_LITERAL'"'"''
check "a real assignment and a single-quoted name stay quiet" 0 "$WORK/genuine"

if [ "$fail" = 0 ]; then
  echo "check-comparison-base-step: every case produced the exit status it must"
else
  echo "check-comparison-base-step: a case did not produce the exit status it must" >&2
fi
exit $fail
