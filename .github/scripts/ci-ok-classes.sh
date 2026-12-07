#!/usr/bin/env bash
# ci-ok's class of a router's jobs, read off each job's own `if:` by ci-ok-classes.jq (its header
# says how), printed as one JSON object: planned, the jobs their own start gate starts, each mapped
# to that output of `changes`, which ci-ok holds to success where the gate is true and to a skip
# elsewhere; always_run, the jobs ci-ok holds to success on every run but a formal-models-deep
# dispatch; same_head, the jobs the skip term holds back on a skip run alone, which ci-ok holds to
# success on every other run but such a dispatch; deep_run, those it holds to success on such a
# dispatch; deep_only and not_deep, those it holds to a skip on every other run and on such a
# dispatch; and unclassified, the jobs whose `if:` tests an output of `changes` in any other way.
# With --outputs, the same seven as step outputs, one `name=<JSON>` line each, for
# `>> "$GITHUB_OUTPUT"`.
#
# The ci-ok job runs it before its verdict, and ci-ok-report.sh before the verdict it posts; both
# hand ci-ok.sh the jobs it holds to success (always_run and same_head, or deep_run on such a
# dispatch), the planned jobs, and the ci-ok job the jobs it holds to a skip. No list of the jobs is
# written in ci.yaml but ci-ok's needs: and CI_OK_EXEMPT: a job's `if:` is the one place that says
# when it runs.
#
# Exits non-zero, printing nothing on standard output, when the file cannot be read as YAML or
# CI_OK_EXEMPT is not a JSON array.
#
# Run from anywhere: .github/scripts/ci-ok-classes.sh <workflow> [--outputs]
# Its tests are in ci-ok-report.test.sh.
set -euo pipefail
shopt -s inherit_errexit

if [ $# -lt 1 ] || [ $# -gt 2 ] || { [ $# -eq 2 ] && [ "$2" != --outputs ]; }; then
  echo "ci-ok-classes.sh: usage: ci-ok-classes.sh <workflow> [--outputs]" >&2
  exit 2
fi
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
document=$(yq -o=json '.' "$1")
classes=$(jq -c -f "$script_dir/ci-ok-classes.jq" <<<"$document")
if [ $# -eq 2 ]; then
  jq -r 'to_entries[] | "\(.key)=\(.value | tojson)"' <<<"$classes"
else
  printf '%s\n' "$classes"
fi
