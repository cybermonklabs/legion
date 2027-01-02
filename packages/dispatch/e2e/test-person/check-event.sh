#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
Usage: check-event.sh <event id> <issue> <event head before the move> <person email> [<move>]

Read one event from Dispatch's event feed the way the daemon reads it (GET /api/v2/events with
the agent token) and test that it records a person's move: the issue named, an id above the head
read before the move, actor kind user, actor id the person, proven true, no act and so no session,
and the type and payload of the move:
  (none)                     type issue.updated
  <status> or status:<status> type issue.updated, changing status to <status>
  answer:<ask id>            type ask.answered, of that ask
  approve:<document id>      type artifact.approved, of that document
Print one line of JSON with each failed clause and exit 1 when any clause fails.

Environment: TEST_PERSON_DISPATCH_URL (Dispatch's origin), TEST_PERSON_AGENT_TOKEN_FILE (a file
that holds the agent token the daemon of the stack uses), and TEST_PERSON_RAW_ANSWER (optional: a
file to write Dispatch's answer to, unchanged, with the time of the read in a second file beside
it, <file>.read-at).
EOF
}

[[ $# -eq 4 || $# -eq 5 ]] || {
  usage
  exit 2
}
event_id=$1 issue=$2 head=$3 person=$4 move=${5:-}
[[ $event_id =~ ^[0-9]+$ && $head =~ ^[0-9]+$ ]] || {
  usage
  exit 2
}
: "${TEST_PERSON_DISPATCH_URL:?TEST_PERSON_DISPATCH_URL must name the origin of Dispatch}"
: "${TEST_PERSON_AGENT_TOKEN_FILE:?TEST_PERSON_AGENT_TOKEN_FILE must name the file of the agent token}"

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
auth="$(mktemp)"
trap 'rm -f -- "$auth"' EXIT
printf 'Authorization: Bearer %s\n' "$(tr -d '\n' <"$TEST_PERSON_AGENT_TOKEN_FILE")" >"$auth"
read_at="$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)"
answer="$(curl -fsS --max-time 30 -H "@$auth" "$TEST_PERSON_DISPATCH_URL/api/v2/events?after=$((event_id - 1))&limit=1")"
if [[ -n ${TEST_PERSON_RAW_ANSWER:-} ]]; then
  printf '%s\n' "$answer" >"$TEST_PERSON_RAW_ANSWER"
  printf 'GET /api/v2/events?after=%s&limit=1 read at %s\n' "$((event_id - 1))" "$read_at" >"$TEST_PERSON_RAW_ANSWER.read-at"
fi
result="$(jq -c --argjson id "$event_id" --arg issue "$issue" --argjson head "$head" --arg person "$person" \
  --arg move "$move" -f "$here/event.jq" <<<"$answer")"
printf '%s\n' "$result"
jq -e '.pass' <<<"$result" >/dev/null
