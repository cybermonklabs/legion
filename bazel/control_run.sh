#!/usr/bin/env bash
set -euo pipefail

# Each RUN line names an exact case. Plain diagnostics apply to each of those
# cases; tab-separated case/diagnostic pairs bind different assertions to
# different cases in the same run. Optional third and fourth fields name
# supporting test output and, if it comes from rig cleanup, its emitting case.
control=$1 run_lines=$2 messages=$3
shift 3
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/control-run.XXXXXXXX")
[[ $work == /* ]] || work=$PWD/$work
raw=$work/outer guest=$work/guest
trap 'rm -f "$raw" "$guest"; rmdir "$work"' EXIT
status=0
TIMEFORMAT="control $control: mutant wall=%3R s user=%3U s sys=%3S s"
{ time LEGION_GO_CONTROL_GUEST_LOG=$guest "$@" -test.v=test2json >"$raw" 2>&1; } || status=$?
logs=("$raw")
if [[ -f $guest ]]; then logs+=("$guest"); fi

# Go emits NAME on a switch between parallel cases, and marks assertion output
# separately from logs. A terminal parent failure is not a child result.
if CONTROL_RUN_LINES=$run_lines CONTROL_MESSAGES=$messages LC_ALL=C awk \
    -v status="$status" -v control="$control" -v invocation="${work##*/}" '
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
  function report_name(line,    result) {
    sub(/^[[:space:]]*--- /, "", line)
    split(line, result, " ")
    return result[2]
  }
  function report_action(line) {
    sub(/^[[:space:]]*--- /, "", line)
    return substr(line, 1, index(line, ":") - 1)
  }
  BEGIN {
    nested = ARGC == 3
    report = "^[[:space:]]*--- (PASS|FAIL|SKIP): [^[:space:]]+ \\([0-9.]+s\\)$"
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
  # Only the private report can carry guest evidence. The framed outer
  # parent and package result must independently agree with the guest exit.
  nested && FILENAME == ARGV[1] {
    line = $0
    if (sub(/^\026/, "", line)) {
      if (line ~ /^=== RUN   /) outer_started[substr(line, 11)]++
      if (line ~ report) {
        name = report_name(line)
        outer_finished[name]++
        outer_terminal[name] = report_action(line)
      }
      if (line == "PASS" || line == "FAIL") outer_end = line
    }
    gsub(/[\016\017\033]/, "", line)
    print line
    next
  }
  nested && FNR == 1 {
    if (split($0, header, "\t") == 4 && header[1] == "legion-control-guest" && header[2] == invocation) {
      guest_parent = header[3]
      guest_status = header[4]
    }
    next
  }
  nested && guest_end { guest_invalid = 1; next }
  nested && $0 == "legion-control-guest-end" { guest_end = 1; next }
  /^\026/ {
    line = substr($0, 2)
    if (!nested) print line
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
      if (line ~ report) {
        name = report_name(line)
        finished[name]++
        terminal[name] = report_action(line)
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
    if (!nested) print output
    if (started[active] != 1 || finished[active]) next
    for (i = 1; i <= n; i++) {
      if (evidence_case[i] == active && supporting[i] != "" && index(output, supporting[i])) evidence[i] = 1
    }
  }
  END {
    ran = 0
    if (nested) {
      expected = guest_status ~ /^[01]$/ && status == guest_status ? (status == 0 ? "PASS" : "FAIL") : ""
      if (!guest_end || !expected || guest_parent !~ /^Test[^\/[:space:]]+$/ ||
          outer_started[guest_parent] != 1 || outer_finished[guest_parent] != 1 ||
          outer_terminal[guest_parent] != expected || outer_end != expected ||
          started[guest_parent] != 1 || finished[guest_parent] != 1 ||
          terminal[guest_parent] != expected || package_end != expected) guest_invalid = 1
      for (test in required) {
        if (test != guest_parent && index(test, guest_parent "/") != 1) guest_invalid = 1
      }
    }
    for (test in required) {
      if (started[test]) ran++
      if (started[test] != 1 || finished[test] != 1 || terminal[test] == "SKIP") {
        incomplete = 1
        printf "control %s: UNKNOWN: %s was missing, skipped or incomplete\n", control, test
      } else if (terminal[test] != "FAIL") {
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
    else if (guest_invalid) verdict = "UNKNOWN: invalid or incomplete guest test report"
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
' "${logs[@]}"; then
  exit 0
fi
exit 1
