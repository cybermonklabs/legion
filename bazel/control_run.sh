#!/usr/bin/env bash
set -euo pipefail

# Each RUN line names an exact case. Plain diagnostics apply to each of those
# cases; tab-separated case/diagnostic pairs bind different assertions to
# different cases in the same run. Optional third and fourth fields name
# supporting test output and, if it comes from rig cleanup, its emitting case.
control=$1 run_lines=$2 messages=$3
shift 3
raw=$(mktemp "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/control-run.XXXXXXXX")
trap 'rm -f "$raw"' EXIT
status=0
TIMEFORMAT="control $control: mutant wall=%3R s user=%3U s sys=%3S s"
{ time "$@" -test.v=test2json >"$raw" 2>&1; } || status=$?

# Go emits NAME on a switch between parallel cases, and marks assertion output
# separately from logs. A terminal parent failure is not a child result.
if CONTROL_RUN_LINES=$run_lines CONTROL_MESSAGES=$messages LC_ALL=C awk -v status="$status" -v control="$control" '
  function expect(test, text, extra, source) {
    required[test] = 1
    case_of[++n] = test
    want[n] = text
    supporting[n] = extra
    evidence_case[n] = source != "" ? source : test
    if (extra != "") required[evidence_case[n]] = 1
  }
  function check_assertion(test, text,    i) {
    if (started[test] != 1 || finished[test]) return
    for (i = 1; i <= n; i++) {
      if (case_of[i] == test && index(text, want[i])) seen[i] = 1
    }
  }
  BEGIN {
    nr = split(ENVIRON["CONTROL_RUN_LINES"], lines, "\n")
    for (i = 1; i <= nr; i++) {
      if (lines[i] !~ /^=== RUN   [^[:space:]]+$/) invalid = 1
      roots[i] = substr(lines[i], 11)
      required[roots[i]] = 1
    }
    nm = split(ENVIRON["CONTROL_MESSAGES"], lines, "\n")
    for (i = 1; i <= nm; i++) {
      nf = split(lines[i], fields, "\t")
      if (nf == 1 && nr && fields[1] != "") {
        for (j = 1; j <= nr; j++) expect(roots[j], fields[1], "", "")
      } else if (nf >= 2 && nf <= 4 && fields[1] ~ /^[^[:space:]]+$/ && fields[2] != "" &&
                 (nf < 4 || (fields[3] != "" && fields[4] ~ /^[^[:space:]]+$/))) {
        expect(fields[1], fields[2], fields[3], fields[4])
      } else invalid = 1
    }
  }
  /^\026/ {
    line = substr($0, 2)
    print line
    if (line ~ /^=== RUN   /) {
      active = substr(line, 11)
      started[active]++
    } else if (line ~ /^=== (CONT|NAME)  /) {
      active = substr(line, 11)
    } else if (line ~ /^=== (ATTR  |ARTIFACTS )/) {
      split(line, attr, / +/)
      active = attr[3]
    } else {
      active = ""
      if (line ~ /^[[:space:]]*--- (PASS|FAIL|SKIP): [^[:space:]]+ \([0-9.]+s\)$/) {
        sub(/^[[:space:]]*--- /, "", line)
        split(line, result, " ")
        finished[result[2]]++
        terminal[result[2]] = result[1]
      } else if (line == "FAIL" || line == "PASS") {
        package_end = line
      }
    }
    next
  }
  {
    output = $0
    if ($0 ~ /[\016\017\033]/) {
      output = ""; assertion = ""
      for (i = 1; i <= length($0); i++) {
        c = substr($0, i, 1)
        if (c == "\033" && i < length($0)) c = substr($0, ++i, 1)
        else if (c == "\017") { in_error[active] = 1; continue }
        else if (c == "\016") {
          check_assertion(active, assertion)
          assertion = ""; in_error[active] = 0
          continue
        }
        output = output c
        if (in_error[active]) assertion = assertion c
      }
    } else {
      assertion = in_error[active] ? $0 : ""
    }
    check_assertion(active, assertion)
    print output
    if (started[active] != 1 || finished[active]) next
    for (i = 1; i <= n; i++) {
      if (evidence_case[i] == active && supporting[i] != "" && index(output, supporting[i])) evidence[i] = 1
    }
  }
  END {
    ran = 0
    for (test in required) {
      if (started[test]) ran++
      if (started[test] != 1 || finished[test] != 1 || terminal[test] == "SKIP:") {
        incomplete = 1
        printf "control %s: UNKNOWN: %s was missing, skipped or incomplete\n", control, test
      } else if (terminal[test] != "FAIL:") {
        missing = 1
        printf "control %s: %s passed against the mutant\n", control, test
      }
    }
    for (i = 1; i <= n; i++) {
      if (!seen[i] || (supporting[i] != "" && !evidence[i])) {
        missing = 1
        printf "control %s: %s did not report %s%s%s\n", control, case_of[i], want[i],
          (supporting[i] == "" ? "" : " with evidence "), supporting[i]
      }
    }
    if (invalid || !n) verdict = "UNKNOWN: invalid witness registration"
    else if (!ran) verdict = "UNKNOWN: the run executed no test"
    else if (incomplete) verdict = "UNKNOWN: the mutant run did not complete every required test"
    else if (status == 0 && package_end == "PASS") verdict = "the test passed against the mutant"
    else if (status != 1 || package_end != "FAIL") verdict = "UNKNOWN: no completed mutant failure"
    else if (missing) verdict = "the test failed with another message"
    else {
      for (i = 1; i <= n; i++) printf "control %s: %s: %s\n", control, case_of[i], want[i]
      printf "control %s: caught the expected failure\n", control
      exit 0
    }
    printf "control %s: %s\n", control, verdict
    exit 1
  }
' "$raw"; then
  exit 0
fi
exit 1
