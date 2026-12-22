#!/bin/bash
# gql.sh MODE NAME OWNER REPO EXPR PATH
# One GraphQL capture of the snippet query (FileAtRefs' query plus repository id, databaseId and
# visibility): through the inherited gh in MODE public/private, or through curl in MODE
# broker-public/broker-private, with the bearer from $BEARER sent on curl's stdin (the caller
# sets BEARER inside its own agent-secrets `sh -c`). MODE *public keeps the body as GitHub sent
# it; MODE *private replaces, in memory, every blob text with ASCII filler of the same UTF-8 byte
# length, and the repository id, databaseId and every commit oid with fixed placeholders, before
# anything is written.
# Writes NAME.at, NAME.headers and NAME.body beside this script; prints the status, the rate
# headers and the body with every text shown as its byte length.
set -o pipefail
S=$(dirname "$0")
mode=$1 name=$2 owner=$3 repo=$4 expr=$5 path=$6
query='query GitHubSnippet($owner: String!, $name: String!, $e0: String!, $p0: String!) { repository(owner: $owner, name: $name) { id databaseId visibility c0: object(expression: $e0) { ... on Commit { oid file(path: $p0) { object { ... on Blob { byteSize isBinary isTruncated text } } } } } } }'
date -u +%FT%TZ > "$S/$name.at"
case $mode in
  public|private)
    out=$(gh api graphql --include -f owner="$owner" -f name="$repo" -f e0="$expr" -f p0="$path" -f query="$query" 2>/dev/null)
    ;;
  broker-public|broker-private)
    payload=$(jq -nc --arg q "$query" --arg o "$owner" --arg n "$repo" --arg e "$expr" --arg p "$path" '{query: $q, variables: {owner: $o, name: $n, e0: $e, p0: $p}}')
    out=$(printf 'Authorization: Bearer %s' "$BEARER" | curl -sS -i --suppress-connect-headers -H @- -H 'Content-Type: application/json' -H 'Accept: application/json' --data-binary "$payload" https://api.github.com/graphql)
    ;;
  *) echo "unknown mode $mode" >&2; exit 2 ;;
esac
headers=$(printf '%s\n' "$out" | tr -d '\r' | awk '/^$/{exit} {print}')
body=$(printf '%s\n' "$out" | tr -d '\r' | awk 'f{print} /^$/{f=1}')
sanitize='
  def filler($n): ("sanitized private source line\n" * (($n / 30 | floor) + 1))[0:$n];
  (.. | objects | select(has("text") and (.text | type) == "string")) |= (.text = filler(.text | utf8bytelength))
  | (if (.data.repository | type) == "object" then
       .data.repository |= (
         (if has("id") then .id = "R_SANITIZED_REPOSITORY_NODE_ID" else . end)
         | (if has("databaseId") then .databaseId = 100000001 else . end)
         | (to_entries | map(if (.value | type) == "object" and (.value | has("oid")) then .value.oid = "0000000000000000000000000000000000000c0d" else . end) | from_entries))
     else . end)'
case $mode in
  *private) body=$(printf '%s' "$body" | jq -c "$sanitize" 2>/dev/null) || { echo "sanitize failed; nothing written" >&2; exit 1; } ;;
  *) body=$(printf '%s' "$body" | jq -c .) ;;
esac
printf '%s\n' "$headers" > "$S/$name.headers"
printf '%s\n' "$body" > "$S/$name.body"
printf '%s %s\n' "$name" "$(head -1 "$S/$name.headers")"
grep -iE '^(x-ratelimit-[a-z]+|retry-after):' "$S/$name.headers" | tr '\n' ' '; echo
jq -c '(.. | objects | select(has("text") and (.text | type) == "string")) |= (.text = "<\(.text | utf8bytelength) bytes>")' "$S/$name.body"
