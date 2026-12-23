#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

for input in GH_TOKEN GITHUB_REPOSITORY HEAD_SHA CHECK_NAME CONCLUSION TITLE SUMMARY_FILE DETAILS_URL EXTERNAL_ID; do
  if [ -z "${!input:-}" ]; then
    echo "::error::post-check-run.sh needs $input in its environment"
    exit 1
  fi
done
case $CONCLUSION in
  success | neutral | failure) ;;
  *)
    echo "::error::post-check-run.sh posts success, neutral or failure, not '$CONCLUSION'"
    exit 1
    ;;
esac

body=$(mktemp)
trap 'rm -f "$body"' EXIT
jq -n --arg name "$CHECK_NAME" --arg sha "$HEAD_SHA" --arg conclusion "$CONCLUSION" \
  --arg url "$DETAILS_URL" --arg title "$TITLE" --arg external_id "$EXTERNAL_ID" \
  --rawfile summary "$SUMMARY_FILE" \
  '{name: $name, head_sha: $sha, status: "completed", conclusion: $conclusion, details_url: $url,
    external_id: $external_id,
    output: {title: $title, summary: ($summary | .[0:65000])}}' >"$body"
if posted=$(gh_read gh api --method POST "repos/$GITHUB_REPOSITORY/check-runs" --input "$body" --jq '.html_url'); then
  echo "posted $CHECK_NAME ($CONCLUSION) on $HEAD_SHA: $posted"
  exit 0
fi
echo "::error::GitHub refused the $CHECK_NAME check run on $HEAD_SHA at every attempt gh-read.sh made"
exit 1
