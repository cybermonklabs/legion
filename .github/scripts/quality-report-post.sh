#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

refuse() {
  echo "::error::quality-report-post.sh: $1; nothing is posted" >&2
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
field() {
  jq -r --arg name "$1" '.[$name] | if type == "string" or type == "number" then tostring else "" end' "$provenance"
}
run_id=$(field run_id)
run_attempt=$(field run_attempt)
head_sha=$(field head_sha)
[ "$run_id" = "$RUN_ID" ] ||
  refuse "the artifact names run '${run_id:-none}', and the event's run is $RUN_ID"
[ "$run_attempt" = "$RUN_ATTEMPT" ] ||
  refuse "the artifact names attempt '${run_attempt:-none}' of run $RUN_ID, and the event's attempt is $RUN_ATTEMPT"
[ "$head_sha" = "$HEAD_SHA" ] ||
  refuse "the artifact names head '${head_sha:-none}', and the event's head is $HEAD_SHA"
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
