#!/usr/bin/env bash
set -euo pipefail

test "$GITHUB_EVENT_NAME" = push
test "$GITHUB_REF" = refs/heads/main
test "$GITHUB_WORKFLOW_REF" = "$GITHUB_REPOSITORY/.github/workflows/release.yaml@refs/heads/main"
[[ $GITHUB_SHA =~ ^[0-9a-f]{40}$ && $GITHUB_RUN_ID =~ ^[1-9][0-9]*$ ]]
own_run=$(gh api --method GET "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID")
created=$(jq -ser --arg repo "$GITHUB_REPOSITORY" --arg sha "$GITHUB_SHA" --argjson id "$GITHUB_RUN_ID" '
  if length == 1 then .[0] else error("Expected exactly one workflow run response") end |
  select(.id == $id and .head_sha == $sha and
    .event == "push" and .head_branch == "main" and
    .path == ".github/workflows/release.yaml" and .head_repository.full_name == $repo) |
  .created_at | fromdateiso8601 | todateiso8601
' <<< "$own_run")
page=1
total=''
declare -A seen_runs=()
while :; do
  runs=$(gh api --method GET "repos/$GITHUB_REPOSITORY/actions/workflows/release.yaml/runs?event=push&branch=main&created=%3E%3D$created&per_page=100&page=$page")
  jq -se --arg repo "$GITHUB_REPOSITORY" --arg sha "$GITHUB_SHA" --arg created "$created" \
    --argjson id "$GITHUB_RUN_ID" --argjson page "$page" '
    if length == 1 then .[0] else error("Expected exactly one workflow run list response") end |
    (.total_count | type == "number" and . >= 0 and floor == .) and
    (if .total_count >= 1000 then error("Workflow run search reached the 1000-result limit") else true end) and
    (.workflow_runs | type == "array") and
    (.workflow_runs | length) == ([100, .total_count - ($page - 1) * 100] | min) and
    all(.workflow_runs[];
      (.id | type == "number" and . > 0 and floor == .) and
      .event == "push" and .head_branch == "main" and
      .path == ".github/workflows/release.yaml" and .head_repository.full_name == $repo and
      (.head_sha | type == "string" and test("^[0-9a-f]{40}$")) and
      (.id != $id or .head_sha == $sha) and
      (.created_at | fromdateiso8601 | todateiso8601) >= $created and
      (.status | IN("queued", "in_progress", "completed", "waiting", "requested", "pending")))
  ' <<< "$runs" >/dev/null
  page_total=$(jq -r '.total_count | floor' <<< "$runs")
  if [[ -n "$total" && "$page_total" != "$total" ]]; then
    printf '::error::Workflow run count changed from %s to %s on page %s.\n' "$total" "$page_total" "$page" >&2
    exit 1
  fi
  total=$page_total
  records=$(jq -r '.workflow_runs[] | [(.id | floor), .head_sha, .status] | @tsv' <<< "$runs")
  while IFS=$'\t' read -r run candidate state; do
    [ -n "$run" ] || continue
    if [[ -n "${seen_runs[$run]:-}" ]]; then
      printf '::error::Workflow run %s was listed twice by page %s.\n' "$run" "$page" >&2
      exit 1
    fi
    seen_runs[$run]=1
    if [ "$run" = "$GITHUB_RUN_ID" ] || [ "$state" = completed ] || [ "$candidate" = "$GITHUB_SHA" ]; then
      continue
    fi
    comparison=$(gh api --method GET "repos/$GITHUB_REPOSITORY/compare/$GITHUB_SHA...$candidate?per_page=1")
    status=$(jq -ser --arg base "$GITHUB_SHA" '
      if length == 1 then .[0] else error("Expected exactly one commit comparison response") end |
      select(.base_commit.sha == $base and
        (.merge_base_commit.sha | type == "string" and test("^[0-9a-f]{40}$")) and
        (.ahead_by | type == "number" and . >= 0 and floor == .) and
        (.behind_by | type == "number" and . >= 0 and floor == .) and
        (.status | IN("ahead", "behind", "diverged", "identical"))) |
      if .status == "ahead" then
        select(.ahead_by > 0 and .behind_by == 0 and .merge_base_commit.sha == $base) | .status
      else .status end
    ' <<< "$comparison")
    if [ "$status" = ahead ]; then
      printf 'admitted=false\n' >> "$GITHUB_OUTPUT"
      printf 'Release source %s waits for active descendant %s; no plan or tag was created.\n' "$GITHUB_SHA" "$candidate" >> "$GITHUB_STEP_SUMMARY"
      exit 0
    fi
  done <<< "$records"
  [ "$((page * 100))" -lt "$total" ] || break
  page=$((page + 1))
done
printf 'admitted=true\n' >> "$GITHUB_OUTPUT"
