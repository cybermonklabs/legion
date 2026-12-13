#!/bin/sh
set -e
plan=${1:?configured plan required}
report=${2:?report path required}
cleanup() {
    result=$?
    trap - EXIT HUP INT TERM
    python3 -B .github/scripts/browser_controller_tiny.py stop --plan "$plan" || result=1
    exit "$result"
}
trap cleanup EXIT HUP INT TERM
python3 -B .github/scripts/browser_controller_tiny.py client --plan "$plan" --out "$report"
