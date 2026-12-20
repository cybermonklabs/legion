#!/usr/bin/env bash
set -eo pipefail

mkdir -p "$RUNNER_TEMP/event-fields"
jq --arg event "$GITHUB_EVENT_NAME" --arg sha "$GITHUB_SHA" --arg ref "$GITHUB_REF" '{event_name: $event, sha: $sha, ref: $ref, pull_request: (.pull_request | if . then {number} else null end), inputs: .inputs}' "$GITHUB_EVENT_PATH" > "$RUNNER_TEMP/event-fields/event-fields.json"
