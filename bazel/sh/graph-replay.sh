#!/usr/bin/env bash
# Usage: graph-replay.sh <rlocationpath of @graph_records//:root> <checker> <checker argv...>
# Like harness.sh, copy declared main-repository runfiles into real, writable files and give
# the check its own HOME. The whole-tree and record copies add a cost to measure with timings;
# they preserve discovery and diagnostic reads without opening the undeclared checkout.
set -euo pipefail
marker=${1:?graph-replay.sh needs the declared records root marker}
checker=${2:?graph-replay.sh needs a checker name}
shift 2
[ "$#" -gt 0 ] || { echo "graph-replay.sh needs a checker command" >&2; exit 2; }
record_root=$TEST_SRCDIR/$(dirname "$marker")
[ -f "$TEST_SRCDIR/$marker" ] || { echo "graph-replay.sh: missing declared root $marker" >&2; exit 1; }
root=$TEST_TMPDIR/root
mkdir -p "$root/.graph-audit-records" "$TEST_TMPDIR/home" "$TEST_TMPDIR/gocache"
cp -RL "$TEST_SRCDIR/_main/." "$root/"
if [ -d "$record_root/records/$checker" ]; then
  cp -RL "$record_root/records/$checker/." "$root/.graph-audit-records/"
fi
export HOME=$TEST_TMPDIR/home
export GOCACHE=$TEST_TMPDIR/gocache
unset BAZEL_PATTERNS_STAGING GRAPH_AUDIT_RECORDS
export BAZEL_PATTERNS_BACKEND=replay BAZEL_PATTERNS_RECORD=.graph-audit-records
export PYTHONDONTWRITEBYTECODE=1 CHECK_CLASS=quality
cd "$root"
recorded=$(python3 bazel/bazel_patterns.py head)
if [ -z "${GRAPH_AUDIT_HEAD:-}" ] || [ "$GRAPH_AUDIT_HEAD" != "$recorded" ]; then
  echo "graph-replay.sh: recorded HEAD '$recorded' differs from GRAPH_AUDIT_HEAD '${GRAPH_AUDIT_HEAD-<unset>}'" >&2
  exit 1
fi
exec "$@"
