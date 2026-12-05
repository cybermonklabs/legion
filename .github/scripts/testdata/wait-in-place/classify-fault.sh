#!/usr/bin/env bash
# A classifier the wait cannot read: it stands in for `.github/scripts/ci-ok-replace.sh classify
# <jobs file> <producer job name>`, which prints one line `<producer job name>\t<class>` and exits
# 0, and gets each part of that answer wrong in one way. .github/scripts/wait-in-place.test.sh
# passes it to the wait as CI_OK_REPLACE_SCRIPT, the wait's seam for its classifier, in the row
# that holds the wait's own reading of a classification and its bound on it; the row keeps it
# after the real classifier replaces every other stand-in, since it tests the wait, not the
# classifier.
#
# CLASSIFY_FAULT names the fault:
#   exit           exits 1 at once, printing nothing on stdout: a classifier that could not class
#                  the producer, on every call.
#   hang           sleeps an hour before it exits 1: a classifier that answers after any deadline
#                  the wait has. Its sleep is the one first on PATH, which the harness's fake clock
#                  answers.
#   wrong-name     exits 0 with one line for another job: `<name>-other\toutside`.
#   unknown-class  exits 0 with one line whose class is none of success, outside and failure:
#                  `<name>\tcancelled`.
#   two-lines      exits 0 with two lines, `<name>\toutside` and `<name>\tfailure`.
# CLASSIFY_FAULT_LOG, when set, names a file it appends one line to at each call, before it
# answers: `<date +%s.%N> <fault> <producer job name>`, the time read through the date first on
# PATH, which the fake clock answers too.
set -euo pipefail

if [ "$#" -ne 3 ] || [ "$1" != classify ]; then
  echo "classify-fault.sh: usage: classify-fault.sh classify <jobs file> <producer job name>" >&2
  exit 2
fi
name=$3
fault=${CLASSIFY_FAULT:?CLASSIFY_FAULT must name the fault: exit, hang, wrong-name, unknown-class or two-lines}
if [ -n "${CLASSIFY_FAULT_LOG:-}" ]; then
  printf '%s %s %s\n' "$(date +%s.%N)" "$fault" "$name" >> "$CLASSIFY_FAULT_LOG"
fi
case $fault in
  exit)
    echo "classify-fault.sh: could not class $name" >&2
    exit 1
    ;;
  hang)
    sleep 3600
    exit 1
    ;;
  wrong-name) printf '%s-other\toutside\n' "$name" ;;
  unknown-class) printf '%s\tcancelled\n' "$name" ;;
  two-lines) printf '%s\toutside\n%s\tfailure\n' "$name" "$name" ;;
  *)
    echo "classify-fault.sh: no fault named '$fault'" >&2
    exit 2
    ;;
esac
