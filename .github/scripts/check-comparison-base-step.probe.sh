#!/usr/bin/env bash
# Every way a reviewer made check-comparison-base-step.sh report clean on a broken step, plus the
# fault it exists to catch and the cases that must stay quiet. Each line says what the check must
# do and what it did.
#
# It reads no git history and reaches no network, so it runs as a Bazel test rather than by hand.
# Two fixtures stand in for what it used to fetch: the workflow pair at cybermonklabs/legion's
# 00177825, under testdata/comparison-base-step/pr13945, which carries the faults #13945 landed;
# and the repository's own .github/workflows, which is the tree as it stands. An injected case is
# that second pair with one line added, so a case tests the current workflows rather than a copy
# of them that ages.
set -uo pipefail
GUARD=${1:?usage: $0 <path to check-comparison-base-step.sh> [repository root]}
ROOT=${2:-.}
BROKEN=$ROOT/.github/scripts/testdata/comparison-base-step/pr13945
WORK=$(mktemp -d)
trap 'rm -rf -- "$WORK"' EXIT

copy() { # $1 destination, $2 source directory holding ci.yaml and main-cache.yaml
  mkdir -p "$1/.github/workflows"
  for file in ci.yaml main-cache.yaml; do cp "$2/$file" "$1/.github/workflows/$file"; done
}

fail=0
# A case asserts the exit status AND, for a refusal, the name it must report. Status alone let a
# case pass for the wrong reason: emptying the historical fixture made the check crash with exit
# 1, which the case expecting a refusal accepted, and all nineteen stayed green. Every refusing
# case therefore names what it must find in the check's output.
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

# Every injected case adds lines after the step's `set -euo pipefail`, which both copies hold.
add() { # $1 case name, $2 lines to add
  inject "$1" "/^      - name: Find the comparison base\$/,/^          set -euo pipefail\$/s/^          set -euo pipefail\$/          set -euo pipefail\\n$2/"
}

# The two ends.
copy "$WORK/broken" "$BROKEN"
check "the workflow pair #13945 landed" 1 "$WORK/broken" 'PR_BASE is referenced'
copy "$WORK/clean" "$ROOT/.github/workflows"
check "the workflows as they stand" 0 "$WORK/clean"

inject unshared 's/^    steps: \*package_steps$/    steps: [{run: echo}]/'
check "the worker has its own steps" 1 "$WORK/unshared" 'package-part must use the same steps as ci'

# The first reviewer's four: names its regexes could not see.
add singleindouble '          : "'"'"'$PR_REVIEW_MISSING'"'"'"'
check "a name inside single quotes inside double quotes" 1 "$WORK/singleindouble" 'PR_REVIEW_MISSING is referenced'
add lengthform '          : "${#PR_REVIEW_MISSING}"'
check "a name read as \${#NAME}" 1 "$WORK/lengthform" 'PR_REVIEW_MISSING is referenced'
add prefixassign '          PR_REVIEW_MISSING=fixture true\n          : "$PR_REVIEW_MISSING"'
check "a one-command prefix assignment, not a definition" 1 "$WORK/prefixassign" 'PR_REVIEW_MISSING is referenced'
add assigninstring '          : "if PR_REVIEW_MISSING=fixture"\n          : "$PR_REVIEW_MISSING"'
check "an assignment that is only text inside a string" 1 "$WORK/assigninstring" 'PR_REVIEW_MISSING is referenced'

# A rename leaving one copy unread.
inject renamed 's/^      - name: Find the comparison base$/      - name: Find the base/'
check "the step renamed in one file, so one copy is unread" 1 "$WORK/renamed" 'not 1'

# The second reviewer's four: ways past the ShellCheck run itself.
add tmpdir '          : "$TMPDIR"'
check "a read of TMPDIR, which Actions does not set" 1 "$WORK/tmpdir" 'TMPDIR'
add expr '          : "${{ '"'"'$PR_REVIEW_MISSING'"'"' }}"'
check "a name a GitHub expression emits into the shell" 1 "$WORK/expr" 'substitution'
add disable '          # shellcheck disable=SC2154\n          : "$PR_REVIEW_MISSING"'
check "a shellcheck disable directive silencing the check" 1 "$WORK/disable" 'directive'
add unparsable '          if true; then\n          : "$PR_REVIEW_MISSING"'
check "a script shellcheck cannot parse" 1 "$WORK/unparsable" 'SC10'

# The third reviewer's three: two closed here, the third stated in the script's header.
add inlinedisable '          :; # shellcheck disable=SC2154\n          : "$PR_REVIEW_MISSING"'
check "a shellcheck directive inline after a command" 1 "$WORK/inlinedisable" 'directive'
add eventonly '          : "$GITHUB_BASE_REF"'
check "a name set for pull_request events only" 1 "$WORK/eventonly" 'GITHUB_BASE_REF is referenced'

add quiet '          : "$PR_REVIEW_MISSING"'
SHELLCHECK_OPTS=--format=quiet "$GUARD" "$WORK/quiet" > "$WORK/quiet/out" 2>&1
got=$?
if [ "$got" = 1 ]; then
  printf 'ok    %-52s exit %s\n' "SHELLCHECK_OPTS cannot silence the instrument" "$got"
else
  printf 'BLIND %-52s exit %s, wanted 1\n' "SHELLCHECK_OPTS cannot silence the instrument" "$got"
  sed 's/^/        /' "$WORK/quiet/out" | head -3
  fail=1
fi

# A missing variable in the OTHER file. Every case above injects into ci.yaml, so until this one a
# check that stopped reading main-cache.yaml would have kept all of them green.
rm -rf -- "${WORK:?}/maincache"
copy "$WORK/maincache" "$ROOT/.github/workflows"
sed -i '0,/^          set -euo pipefail$/s//          set -euo pipefail\n          : "$PR_REVIEW_MISSING"/' \
  "$WORK/maincache/.github/workflows/main-cache.yaml"
if cmp -s "$WORK/maincache/.github/workflows/main-cache.yaml" "$ROOT/.github/workflows/main-cache.yaml"; then
  printf 'BROKEN %-51s its sed program changed nothing, so it tested nothing\n' maincache
  fail=1
else
  check "a missing variable in main-cache.yaml's copy" 1 "$WORK/maincache" 'main-cache.yaml'
fi

# An input the check cannot read must not look like a finding. Exit 2 is "could not read", exit 1
# is "found something", and a case expecting 1 must not be satisfied by a missing file.
mkdir -p "$WORK/nofixture/.github/workflows"
cp "$ROOT/.github/workflows/ci.yaml" "$WORK/nofixture/.github/workflows/ci.yaml"
check "a workflow file that is missing" 2 "$WORK/nofixture" 'cannot be read'

# An EMPTIED fixture, not a deleted one. The check reads it, finds no step, and refuses with a
# different reason; the historical case must not be satisfied by that, which is why it names
# $PR_BASE rather than only expecting exit 1.
rm -rf -- "${WORK:?}/emptyfixture"
mkdir -p "$WORK/emptyfixture/.github/workflows"
: > "$WORK/emptyfixture/.github/workflows/ci.yaml"
cp "$BROKEN/main-cache.yaml" "$WORK/emptyfixture/.github/workflows/main-cache.yaml"
check "a workflow file that is empty" 2 "$WORK/emptyfixture" 'no YAML mapping'

# The KNOWN LIMITS the script's header names. Each asserts the miss, so if ShellCheck or this
# check changes and the limit stops being true, this fails and the header has to be corrected
# rather than going on saying something false.
add limitdisplay '          : "$DISPLAY"'
check "known limit: a name ShellCheck assumes, unlisted" 0 "$WORK/limitdisplay"
add limittmpdir '          : "$((TMPDIR + 0))"'
check "known limit: TMPDIR read in arithmetic" 0 "$WORK/limittmpdir"
add limitquoted "          : '\$TMPDIR'"
check "known limit: a single-quoted assumed name is refused" 1 "$WORK/limitquoted" 'TMPDIR' 

# The false positives that must stay quiet. `"'$X'"` expands X and `'$X'` does not, so these two
# lines differ by exactly the thing the third case above tests.
add genuine '          PR_REVIEW_PRESENT=fixture\n          : "$PR_REVIEW_PRESENT"\n          : '"'"'$PR_REVIEW_LITERAL'"'"''
check "a real assignment and a single-quoted name stay quiet" 0 "$WORK/genuine"

if [ "$fail" = 0 ]; then
  echo "check-comparison-base-step: every case produced the exit status it must"
else
  echo "check-comparison-base-step: a case did not produce the exit status it must" >&2
fi
exit $fail
