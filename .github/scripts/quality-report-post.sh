#!/usr/bin/env bash
# Posts the quality-report check run that a pull request's CI run left behind as its
# `quality-report` artifact. .github/workflows/quality-report-post.yaml runs it: a workflow_run job
# that runs main's copy of this file and holds `checks: write`, which no job of the pull request's
# own run holds.
#
# The artifact is data the pull request's run wrote, so this runs nothing from it, and it posts
# nothing unless the artifact proves it is that run's: its provenance.json must name the run id,
# the run attempt and the head commit that the workflow_run event names. An artifact that names
# another run, another attempt or another head is refused, the step fails, and no check run is
# posted. The same refusal is what would show it if a pull request run's workflow_run head_sha were
# ever not the pull request's head, which the `pr-title` job writes into provenance.json: every
# post would then be refused by name rather than land on a commit no ruleset reads.
#
# What it posts, as the lint job posted it before the cut: the conclusion the report wrote
# (success, or neutral where a tool did not read some changed files; anything else, a missing file
# included, is posted as failure), the report's check-summary.md as the summary, and the external
# id `quality-report:<run id>`.
#
# Its inputs, from the step's env:
#   REPORT_DIR         the directory the artifact was downloaded to. It holds provenance.json
#                      ({"run_id", "run_attempt", "head_sha"}), conclusion and check-summary.md,
#                      beside report.json, which this does not read.
#   RUN_ID             github.event.workflow_run.id
#   RUN_ATTEMPT        github.event.workflow_run.run_attempt
#   HEAD_SHA           github.event.workflow_run.head_sha
#   DETAILS_URL        where the check links: the triggering run's page.
#   GH_TOKEN, GITHUB_REPOSITORY, and optionally GH_RETRY_SECONDS, as post-check-run.sh reads them.
#
# Run from anywhere. Its test is quality-report-post.test.sh beside it.
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-log-guard.sh
source "$script_dir/ci-log-guard.sh"

refuse() {
  { printf '%s' "quality-report-post.sh: $1; nothing is posted" | ci_log_command error || exit "$?"; }
  exit 1
}

for input in REPORT_DIR RUN_ID RUN_ATTEMPT HEAD_SHA DETAILS_URL; do
  if [ -z "${!input:-}" ]; then
    refuse "it needs $input in its environment"
  fi
done
[[ $RUN_ID =~ ^[1-9][0-9]*$ ]] || refuse "the event's run id '$RUN_ID' is not a run id"
[[ $RUN_ATTEMPT =~ ^[1-9][0-9]*$ ]] || refuse "the event's run attempt '$RUN_ATTEMPT' is not an attempt"
[[ $HEAD_SHA =~ ^[0-9a-f]{40}$ ]] || refuse "the event's head '$HEAD_SHA' is not a full commit sha"

provenance="$REPORT_DIR/provenance.json"
[ -f "$provenance" ] || refuse "the artifact holds no provenance.json, so nothing says which run wrote it"
if ! jq -e 'type == "object"' "$provenance" > /dev/null 2>&1; then
  refuse "the artifact's provenance.json is not a JSON object"
fi
# Each field is read as text: a run id or an attempt written as a number is the same run.
field() {
  jq -r --arg name "$1" '.[$name] | if type == "string" or type == "number" then tostring else "" end' "$provenance"
}
run_id=$(field run_id)
run_attempt=$(field run_attempt)
head_sha=$(field head_sha)
[ "$run_id" = "$RUN_ID" ] ||
  refuse "the artifact names run '$(ci_log_first_line <<< "${run_id:-none}")', and the event's run is $RUN_ID"
[ "$run_attempt" = "$RUN_ATTEMPT" ] ||
  refuse "the artifact names attempt '$(ci_log_first_line <<< "${run_attempt:-none}")' of run $RUN_ID, and the event's attempt is $RUN_ATTEMPT"
[ "$head_sha" = "$HEAD_SHA" ] ||
  refuse "the artifact names head '$(ci_log_first_line <<< "${head_sha:-none}")', and the event's head is $HEAD_SHA"
echo "quality-report-post.sh: the artifact is run $RUN_ID's, attempt $RUN_ATTEMPT, at $HEAD_SHA"

conclusion=
if [ -f "$REPORT_DIR/conclusion" ]; then
  conclusion=$(tr -d '[:space:]' < "$REPORT_DIR/conclusion")
fi
case $conclusion in
  success) title='Report only' ;;
  neutral) title='A tool did not read some changed files' ;;
  *)
    conclusion=failure
    title='A tool could not run, ran out of time or could not read its input, a path has no class, or the report did not finish'
    ;;
esac

summary="$REPORT_DIR/check-summary.md"
if [ ! -f "$summary" ]; then
  summary=$(mktemp)
  trap 'rm -f "$summary"' EXIT
  echo "The quality report of run $RUN_ID wrote no summary." > "$summary"
fi

CHECK_NAME=quality-report CONCLUSION=$conclusion TITLE=$title SUMMARY_FILE=$summary \
  EXTERNAL_ID="quality-report:$RUN_ID" "$script_dir/post-check-run.sh"
