#!/usr/bin/env bash
# Runs browser rows at the tree's head and under each control patch, in one build Job.
# Usage (at the repository root, inside the Job): bash .controls/run.sh .controls/plan.tsv
# plan.tsv: one line per run, tab-separated: id, patch (a path under .controls/, or HEAD),
# expect (pass or fail), and the command, run in packages/dispatch. A HEAD line runs on the tree
# as committed; a patch line applies the patch, rebuilds the web bundle when the patch touches
# packages/dispatch/web, runs the command, then puts the tree back. Each run's verdict is printed
# as one RESULT line, and the Job exits 1 when any run did not end as expected.
set -u
PLAN=${1:?plan}
ROOT=$(pwd)
OUT=/work/out/controls
mkdir -p "$OUT"
# The bundle's build runs again under each patch that touches the web sources, in one pod, and has
# run out of node's default heap there; a larger heap changes no output.
export NODE_OPTIONS="${NODE_OPTIONS:+$NODE_OPTIONS }--max-old-space-size=6144"
bun install --frozen-lockfile --ignore-scripts >/dev/null || exit 3
(cd packages/dispatch && bun run build:contracts >/dev/null && bun run build:web >"$OUT/build-head.log" 2>&1) || { tail -c 4000 "$OUT/build-head.log"; exit 3; }
built=HEAD
bad=0
# The bundle on disk is the one `built` names; a run needs a rebuild when its tree's web sources
# differ from those: its own patch touches them, or the last bundle was built under one that did.
touches_web() { [ "$1" != HEAD ] && grep -q '^+++ b/packages/dispatch/web/' "$1"; }
needs_build() { [ "$1" != "$built" ] && { touches_web "$1" || touches_web "$built"; }; }
while IFS=$'\t' read -r id patch expect command; do
  [ -z "$id" ] || [ "${id:0:1}" = "#" ] && continue
  if [ "$patch" != HEAD ]; then
    if ! git apply "$patch" 2>"$OUT/$id.apply"; then
      echo "RESULT $id $patch expect=$expect got=apply-failed verdict=BAD"; cat "$OUT/$id.apply"; bad=1; continue
    fi
  fi
  if needs_build "$patch"; then
    (cd packages/dispatch && bun run build:web >"$OUT/build-$id.log" 2>&1) || { echo "RESULT $id $patch expect=$expect got=build-failed verdict=BAD"; tail -c 2000 "$OUT/build-$id.log"; bad=1; git checkout -- . ; git clean -fdq -e .controls; continue; }
    built=$patch
  fi
  (cd packages/dispatch && DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin bash -c "$command" >"$OUT/$id.log" 2>&1)
  status=$?
  got=$([ $status -eq 0 ] && echo pass || echo fail)
  verdict=$([ "$got" = "$expect" ] && echo ok || echo BAD)
  [ "$verdict" = ok ] || bad=1
  echo "RESULT $id $patch expect=$expect got=$got exit=$status verdict=$verdict"
  grep -aE '^\s+[0-9]+ (passed|failed|skipped|flaky)|✘|Error: ' "$OUT/$id.log" | head -12
  if [ "$patch" != HEAD ]; then
    git checkout -- . && git clean -fdq -e .controls
  fi
  cd "$ROOT"
done <"$PLAN"
echo "CONTROLS $([ $bad -eq 0 ] && echo ALL-AS-EXPECTED || echo SOME-NOT-AS-EXPECTED)"
exit $bad
