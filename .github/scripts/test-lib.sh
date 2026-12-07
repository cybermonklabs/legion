#!/usr/bin/env bash
# Sourced by the `.test.sh` harnesses beside it (release-push, check-bun-version): the counters,
# the per-case reporter, the predicates more than one of them spells the same way, and the two
# helpers that write a control's copy of a script with one text changed. Each harness keeps its own
# fixtures — what they share is how a case is reported, counted and judged, and how a copy is made.
#
# A harness sources this, runs its cases with `check <description> <true|false>`, and ends with
# `summary <what was tested>`, which prints the tally and exits non-zero if anything failed.
#
# Not executable: `source "$(dirname "${BASH_SOURCE[0]}")/test-lib.sh"`.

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

# contains <text> <regex>: true/false for check; greps the whole text.
#
# A here-string, not a pipe. `printf … | grep -q` makes grep exit at the first match while
# printf is still writing, so printf takes SIGPIPE and, under the harnesses' `set -o pipefail`,
# the pipeline reports 141 and a matching text is reported as a MISS. It is a race, so it shows
# up as one assertion failing in maybe one run of six, a different assertion each time, with
# the case count unchanged — which is what makes it look like a mystery rather than a bug.
# Measured on a 4000-line text with a match on line 1: 300/300 spurious with the pipe, 0/300
# with the here-string.
contains() { grep -q -- "$2" <<<"$1" && echo true || echo false; }

# has_text <text> <string>: true/false for check, a fixed-string match, for a string that holds [, $
# or another character contains would read as a regex.
has_text() { grep -Fq -- "$2" <<<"$1" && echo true || echo false; }

# all_true <value>...: true when every value is true.
all_true() {
  local value
  for value in "$@"; do
    [ "$value" = true ] || { echo false; return 0; }
  done
  echo true
}

# held <on the script> <on the copy>: true when a case holds on the script under test and fails on
# a control's copy of it.
held() { [ "$1" = true ] && [ "$2" = false ] && echo true || echo false; }

# regex_copy <label> <source> <target> <pattern> <replacement>: writes <target>, <source> changed by
# Python's re.subn of <pattern> with <replacement>; where the pattern matches nothing it writes
# nothing and fails, printing "<label> holds nothing that matches <pattern>". The harness's own copy
# function makes the directory, the links and the mode around it, and names the file in <label>.
regex_copy() {
  python3 - "$@" <<'PY'
import re
import sys

label, source, target, pattern, replacement = sys.argv[1:]
text = open(source, encoding="utf-8").read()
changed, n = re.subn(pattern, replacement, text)
if n == 0:
    sys.exit(f"{label} holds nothing that matches {pattern!r}")
open(target, "w", encoding="utf-8").write(changed)
PY
}

# exact_copy <source> <target> <text> <replacement> [<text> <replacement>]...: writes <target>,
# <source> with each <text> replaced by its <replacement>, in order; where the source cannot be read
# or holds a <text> other than exactly once (after the pairs before it), it writes nothing and
# fails, printing why.
exact_copy() {
  python3 - "$@" <<'PY'
import sys

source, target, pairs = sys.argv[1], sys.argv[2], sys.argv[3:]
try:
    body = open(source, encoding="utf-8").read()
except OSError as error:
    sys.exit(f"the script cannot be read: {error}")
for text, replacement in zip(pairs[::2], pairs[1::2]):
    if body.count(text) != 1:
        sys.exit(f"the script holds {text!r} {body.count(text)} times, not once")
    body = body.replace(text, replacement)
open(target, "w", encoding="utf-8").write(body)
PY
}

summary() { # summary WHAT-WAS-TESTED
  echo
  echo "---"
  echo "Results: $PASS passed, $FAIL failed"
  if [ "$FAIL" -gt 0 ]; then
    exit 1
  fi
  echo "PASS: $1"
}
