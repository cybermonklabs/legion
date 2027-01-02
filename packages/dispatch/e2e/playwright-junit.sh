#!/usr/bin/env bash

playwright_junit_leg() {
  local leg=$1 report=${XML_OUTPUT_FILE:-} status=0 report_status=0
  shift
  if [[ -z "$report" ]]; then
    "$@"
    return $?
  fi

  XML_OUTPUT_FILE="$leg" "$@" || status=$?
  if [[ -e "$leg" ]] || ((status == 0)); then
    python3 - "$report" "$leg" "$status" <<'PY' || report_status=$?
from decimal import Decimal, InvalidOperation
from pathlib import Path
import sys
from xml.etree import ElementTree as ET

counts = ("tests", "failures", "skipped", "errors")

def read(path, require_cases=False):
    root = ET.parse(path).getroot()
    if root.tag != "testsuites" or "id" not in root.attrib:
        raise ValueError(f"{path}: expected Playwright JUnit")
    if require_cases and not any(
        case.find("skipped") is None or case.find("properties/property[@name='legion.case-timing']") is not None
        for case in root.findall("testsuite/testcase")
    ):
        raise ValueError(f"{path}: expected Playwright JUnit with at least one executed case")
    totals = {key: int(root.attrib[key]) for key in counts}
    duration = Decimal(root.attrib["time"])
    if min(totals.values()) < 0 or not duration.is_finite() or duration < 0:
        raise ValueError(f"{path}: invalid Playwright JUnit totals")
    return root, totals, duration

report, leg = map(Path, sys.argv[1:3])
try:
    root, totals, duration = read(leg, require_cases=sys.argv[3] == "0")
    if report.exists():
        previous, previous_totals, previous_duration = read(report)
        previous.extend(root)
        previous.attrib.update({key: str(previous_totals[key] + totals[key]) for key in counts})
        previous.set("time", str(previous_duration + duration))
        root = previous
    ET.ElementTree(root).write(report, encoding="utf-8", xml_declaration=True)
except (ET.ParseError, InvalidOperation, KeyError, OSError, ValueError) as error:
    sys.exit(f"Playwright report {leg}: {error}")
PY
  fi
  if ((status != 0)); then
    return "$status"
  fi
  return "$report_status"
}
