#!/usr/bin/env bash
# The merge job's verdict, which its four readings do not give: they report, and this one fails
# the job, on a dashboard job that did not succeed, on any other upstream job whose result is
# neither success nor skipped, on a selected layout job that did not succeed, and on a merged
# report that holds a failed row.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-verdict.sh [--no-reading-three] <binaries> <dashboard>
#       <shard> <alone> <multiprocess> <visual> <layout> <layout-selected>
#
# The seven results name binaries, dashboard, shard, alone, multiprocess, visual and layout.
# <layout-selected> is true for a direct full-lane call or a configured selection of layout,
# false otherwise. A selected layout must succeed: a skip or an absent result is not evidence.
# Embedder and ask-card upload no blob; their failures fail the caller and reading three names
# them. Each result is success, skipped, failure or cancelled.
#
# The dashboard result is read apart, and `success` is the only one it admits, an empty argument
# included. The jobs that run rows serve what that job built, and its `if:` admits it in every
# call that selects one of them: a `skipped` there is a producer that did not run, which leaves
# every one of those jobs skipped as well, and the six results below read a lane that ran
# nothing exactly as they read a lane whose jobs the lane's own `if:` held back.
# The lanes keep that reading: the alone, layout, two-process and visual jobs skip by their own
# `if:` on the lanes that do not run them. Layout's selection is read apart, below.
#
# They are arguments rather than keys of the step's `env:`, for the reason
# .github/ci-notes/dispatch-browser.md#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget
# gives.
#
# It reads $RUNNER_TEMP/report.json, the report the merge step wrote, for the failed rows of the
# run. The third of the job's failures, a leg that owed a blob report and uploaded none, is
# reading one's, where it is found.
# The runner sets $RUNNER_TEMP for every step.
#
# Run from anywhere, with $RUNNER_TEMP set:
#   .github/scripts/dispatch-browser-verdict.sh success success success skipped skipped success skipped false
# CI runs it in dispatch-browser.yaml's merge job (and, with --no-reading-three, its
# merge-references job, which runs no reading three).
set -euo pipefail

usage() {
  echo "::error::dispatch-browser-verdict.sh takes seven job results and layout's selection:" \
    ".github/scripts/dispatch-browser-verdict.sh [--no-reading-three] <binaries> <dashboard>" \
    "<shard> <alone> <multiprocess> <visual> <layout> <layout-selected>. It was given: $*"
  exit 1
}

reading_three=true
if [ "${1:-}" = "--no-reading-three" ]; then
  reading_three=false
  shift
fi
[ "$#" -eq 8 ] || usage "$@"
case "$8" in true | false) ;; *) usage "$@" ;; esac
failed=0
case "$2" in
  success) ;;
  *)
    echo "::error::the dashboard job's result is ${2:-<none>}, and every job that runs rows" \
      "serves what that job built: only success is a run of this workflow"
    failed=1
    ;;
esac
for pair in "binaries:$1" \
  "shard:$3" "alone:$4" \
  "multiprocess:$5" "visual:$6" "layout:$7"; do
  case "${pair#*:}" in
    success | skipped) ;;
    *)
      echo "::error::the ${pair%%:*} job's result is ${pair#*:}, which is neither success nor skipped"
      failed=1
      ;;
  esac
done
if [ "$8" = true ] && [ "$7" != success ]; then
  echo "::error::the layout job was selected but ended ${7:-<none>}; only success proves its rows ran"
  failed=1
fi
report="$RUNNER_TEMP/report.json"
if [ -f "$report" ]; then
  unexpected=$(jq '.stats.unexpected' "$report")
  if [ "$unexpected" -gt 0 ]; then
    if [ "$reading_three" = true ]; then
      echo "::error::the merged report holds $unexpected failed rows;" \
        "reading three above says which legs they came from"
    else
      echo "::error::the merged report holds $unexpected failed rows"
    fi
    failed=1
  fi
fi
exit "$failed"
