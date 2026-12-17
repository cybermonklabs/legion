#!/usr/bin/env bash
PASS=0
FAIL=0

check() {
  local desc="$1" result="$2"
  if [ "$result" = "true" ]; then
    echo "  PASS: $desc"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $desc"
    FAIL=$((FAIL + 1))
  fi
}

is() { [ "$1" = "$2" ] && echo true || echo false; }

# A here-string, not a pipe. `printf … | grep -q` makes grep exit at the first match while
# printf is still writing, so printf takes SIGPIPE and, under the harnesses' `set -o pipefail`,
# the pipeline reports 141 and a matching text is reported as a MISS. It is a race, so it shows
# up as one assertion failing in maybe one run of six, a different assertion each time, with
# the case count unchanged — which is what makes it look like a mystery rather than a bug.
contains() { grep -q -- "$2" <<<"$1" && echo true || echo false; }

summary() { # summary WHAT-WAS-TESTED
  echo
  echo "---"
  echo "Results: $PASS passed, $FAIL failed"
  if [ "$FAIL" -gt 0 ]; then
    exit 1
  fi
  echo "PASS: $1"
}
