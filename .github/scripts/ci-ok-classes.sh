#!/usr/bin/env bash
# ci-ok's three classes of a router's jobs, read off each job's own `if:` by ci-ok-classes.jq
# (its header says how), printed as one JSON object: selected_by (job to {key, hold, schedule}),
# pull_request_only, always_run and unclassified, beside exempt and release_comparison, the jobs
# the key-line markers below name. With --outputs, the same as step outputs, for
# `>> "$GITHUB_OUTPUT"`.
#
# The ci-ok job runs it before its verdict, and ci-ok-report.sh before the verdict it posts; both
# hand the derived facts to ci-ok.sh. Each caller's if: is its one selection source; no second
# job-to-filter map is authored here. ci_ok_classes.py runs this script for every Python reader,
# so the markers are read here alone.
#
# A job's key line carries its markers, as a YAML line comment, the one place a calling job and an
# inline job both have: `<job>:  # ci-ok: outside its accounting` holds the job outside ci-ok's
# accounting, and `<job>:  # ci-release-comparison: <rank>` admits it to the release comparison,
# ranked. They are read with yq (`key | line_comment`) before the file is converted to JSON, since
# the conversion drops every comment, and handed to the program as $markers.
#
# Exits non-zero, printing nothing on standard output, when the file cannot be read as YAML or a
# marker cannot be read (ci-ok-classes.jq says which).
#
# Run from anywhere: .github/scripts/ci-ok-classes.sh <workflow> [--outputs]
# Its tests are in ci-ok-report.test.sh, which ci.yaml's test job runs.
set -euo pipefail
shopt -s inherit_errexit

if [ $# -lt 1 ] || [ $# -gt 2 ] || { [ $# -eq 2 ] && [ "$2" != --outputs ]; }; then
  echo "ci-ok-classes.sh: usage: ci-ok-classes.sh <workflow> [--outputs]" >&2
  exit 2
fi
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
markers=$(yq -o=json '.jobs // {} | with_entries(.value = (.key | line_comment))' "$1")
document=$(yq -o=json '.' "$1")
classes=$(jq -c --argjson markers "$markers" -f "$script_dir/ci-ok-classes.jq" <<<"$document")
if [ $# -eq 2 ]; then
  jq -r 'to_entries[] | "\(.key)=\(.value | tojson)"' <<<"$classes"
else
  printf '%s\n' "$classes"
fi
