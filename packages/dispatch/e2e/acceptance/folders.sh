#!/usr/bin/env bash
# Drives issue folders and document placement end to end against a booted Dispatch server
# (`bun run dispatch:local`), exercising the real HTTP resource routes and live feed:
#
#   lifecycle  creates nested folders, renames, moves, refuses self/descendant cycles, files a
#              document and verifies its identity, ref_key, versions and links stay unchanged,
#              and deletes an intermediate folder verifying only direct children reparent to its
#              parent while deeper relationships stay intact and no document or folder disappears.
#   bound      uploads a document whose ref_key exceeds 1,024 bytes (within the 2,692-byte key cap),
#              attempts to file it, asserts 400 INVALID_FOLDER naming the document id, slug, address
#              length and 1024, then confirms placement stays null and no artifact.placed event landed.
#   live       connects a second reader to GET /ws/live (events view) and verifies each committed
#              folder event (folder.created, folder.renamed, folder.moved, artifact.placed,
#              folder.removed) reaches the second reader live.
#   node-mode  reports SKIP until the owner-mode loader and shared operations transaction are
#              available on main.
#
# Inputs: DISPATCH_URL, DISPATCH_TOKEN (or DISPATCH_TOKEN_FILE), PROJECT, DEV_SIGNIN_LOGIN.

# shellcheck disable=SC2016 # single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE \
         DEV_SIGNIN_LOGIN=alice folders.sh
       (DISPATCH_TOKEN_FILE=<file> in place of DISPATCH_TOKEN; DEV_SIGNIN_LOGIN is required because
       folder writes require the person scope.)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL PROJECT DEV_SIGNIN_LOGIN
require_commands bun curl jq
read_bearer

readonly base="${DISPATCH_URL%/}"
base_host="${base#*://}"
readonly origin="${base%%://*}://${base_host%%/*}"
# shellcheck disable=SC2153 # PROJECT is checked by require_env above
readonly project="$PROJECT"
readonly dev_login="$DEV_SIGNIN_LOGIN"
work_dir
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

written=()
closed=()
ws_pid=""

cleanup() {
  local code=$? index issue
  if [[ -n "$ws_pid" ]]; then
    kill "$ws_pid" 2>/dev/null || true
    wait "$ws_pid" 2>/dev/null || true
  fi
  for index in "${!written[@]}"; do
    issue="${written[$index]}"
    if [[ "${closed[$index]}" != 1 ]]; then
      person_api PATCH "/api/v1/issues/$issue" '{"status":"done","reason":"folders.sh cleanup"}' || true
      [[ "$status" == "200" ]] ||
        printf 'folders.sh: could not close %s: HTTP %s: %s\n' "$issue" "$status" "$(body)" >&2
    fi
  done
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Sign in as DEV_SIGNIN_LOGIN into a cookie jar for person-scoped writes.
status="$(curl -sS --max-time 60 -o "$work/body" -w '%{http_code}' -c "$work/cookies" -b "$work/cookies" \
  "$base/auth/_dev/signin?login=$(q "$dev_login")&next=/")"
[[ "$status" == "200" || "$status" == "302" || "$status" == "303" ]] ||
  fail setup "dev sign-in" "HTTP $status: $(body)"
pass setup "signed in as $dev_login"

person_api() {
  local method="$1" path="$2" payload="${3:-}"
  if [[ -n "$payload" ]]; then
    status="$(curl -sS --max-time 60 -o "$work/body" -w '%{http_code}' -X "$method" \
      -b "$work/cookies" -H "Origin: $origin" -H "Content-Type: application/json" \
      -d "$payload" "$base$path")"
  else
    status="$(curl -sS --max-time 60 -o "$work/body" -w '%{http_code}' -X "$method" \
      -b "$work/cookies" -H "Origin: $origin" "$base$path")"
  fi
}

# Create a fresh issue for this run.
person_api POST "/api/v1/issues" \
  "$(jq -cn --arg p "$project" '{project:$p, title:"Folders acceptance run", spec:"# Spec\n\nSee dispatch://PLACEHOLDER.\n"}')"
want_status 201 setup "create issue"
issue_key="$(jq -r '.key' "$work/body")"
written+=("$issue_key")
closed+=(0)
pass setup "created issue $issue_key"

# Start a second live reader connected to GET /ws/live (events view) before folder writes run.
ws_url="${base/http:\/\//ws:\/\/}"
ws_url="${ws_url/https:\/\//wss:\/\/}/ws/live"
cat >"$work/live-reader.ts" <<'EOF'
import { appendFileSync } from "node:fs";

const url = process.env.LIVE_WS_URL!;
const token = process.env.LIVE_BEARER!;
const issueKey = process.env.LIVE_ISSUE_KEY!;
const outFile = process.env.LIVE_OUT_FILE!;
const readyFile = process.env.LIVE_READY_FILE!;

const ws = new WebSocket(url, { headers: { Authorization: `Bearer ${token}` } } as any);
ws.addEventListener("open", () => {
  ws.send(JSON.stringify({ type: "subscribe", sub: "events", view: { kind: "events" } }));
});
ws.addEventListener("message", async (ev) => {
  const frame = JSON.parse(String(ev.data));
  if (frame.type === "events_start") {
    await Bun.write(readyFile, "ready\n");
    return;
  }
  if (frame.type === "event" && frame.event?.issue_key === issueKey) {
    const line = JSON.stringify({ type: frame.event.type, payload: frame.event.payload }) + "\n";
    appendFileSync(outFile, line);
  }
});
ws.addEventListener("error", (err) => {
  console.error("ws error", err);
  process.exit(1);
});
setInterval(() => {}, 1000);
EOF
: >"$work/live-events.jsonl"
LIVE_WS_URL="$ws_url" LIVE_BEARER="$token" LIVE_ISSUE_KEY="$issue_key" \
  LIVE_OUT_FILE="$work/live-events.jsonl" LIVE_READY_FILE="$work/live-ready" \
  bun "$work/live-reader.ts" >"$work/live.log" 2>&1 &
ws_pid="$!"
for _ in $(seq 1 50); do
  [[ -f "$work/live-ready" ]] && break
  sleep 0.1
done
[[ -f "$work/live-ready" ]] || fail live "second reader handshake" "timed out waiting for events_start: $(cat "$work/live.log")"
pass live "second reader subscribed on /ws/live"

# Upload a document with two versions and a citing comment to prove identity/versions/links stay intact.
person_api POST "/api/v2/issues/$issue_key/artifacts" '{"name":"notes.md","content":"# Notes\n\nVersion 1.\n"}'
want_status 201 lifecycle "upload notes.md v1"
doc_id="$(jq -r '.artifact.id' "$work/body")"
doc_ref_key="$(jq -r '.artifact.ref_key' "$work/body")"
doc_slug="$(jq -r '.artifact.slug' "$work/body")"

person_api POST "/api/v2/issues/$issue_key/artifacts" '{"name":"notes.md","content":"# Notes\n\nVersion 2.\n"}'
want_status 201 lifecycle "upload notes.md v2"

person_api POST "/api/v1/issues/$issue_key/comments" \
  "$(jq -cn --arg b "Linking dispatch://$issue_key/artifact/$doc_slug." '{body:$b}')"
want_status 201 lifecycle "comment citing notes.md"
comment_id="$(jq -r '.id' "$work/body")"

# Create nested folders: grandparent -> parent -> child -> grandchild.
person_api POST "/api/v2/issues/$issue_key/folders" '{"name":"Grandparent"}'
want_status 201 lifecycle "create grandparent folder"
gp_id="$(jq -r '.id' "$work/body")"

person_api POST "/api/v2/issues/$issue_key/folders" \
  "$(jq -cn --arg p "$gp_id" '{name:"Parent", parent_id:$p}')"
want_status 201 lifecycle "create parent folder"
parent_id="$(jq -r '.id' "$work/body")"

person_api POST "/api/v2/issues/$issue_key/folders" \
  "$(jq -cn --arg p "$parent_id" '{name:"Child", parent_id:$p}')"
want_status 201 lifecycle "create child folder"
child_id="$(jq -r '.id' "$work/body")"

person_api POST "/api/v2/issues/$issue_key/folders" \
  "$(jq -cn --arg p "$child_id" '{name:"Grandchild", parent_id:$p}')"
want_status 201 lifecycle "create grandchild folder"
gc_id="$(jq -r '.id' "$work/body")"

# Rename and move a folder, and verify cycle refusal.
person_api PATCH "/api/v2/folders/$parent_id" '{"name":"Parent Renamed"}'
want_status 200 lifecycle "rename folder"
expect lifecycle "renamed folder name" '"Parent Renamed"' '.name'

person_api PUT "/api/v2/folders/$gp_id/parent" "$(jq -cn --arg p "$gc_id" '{parent_id:$p}')"
want_status 400 lifecycle "refuse cycle move into descendant"
expect lifecycle "cycle refusal code" '"INVALID_FOLDER"' '.code'

person_api PUT "/api/v2/folders/$gc_id/parent" '{"parent_id":null}'
want_status 200 lifecycle "move grandchild to top level"
expect lifecycle "moved parent_id null" 'null' '.parent_id'

person_api PUT "/api/v2/folders/$gc_id/parent" "$(jq -cn --arg p "$child_id" '{parent_id:$p}')"
want_status 200 lifecycle "move grandchild back under child"
expect lifecycle "moved parent_id child" "$(jq -cn --arg id "$child_id" '$id')" '.parent_id'

# File notes.md into parent and upload a deep doc into grandchild.
person_api PUT "/api/v2/artifacts/$doc_id/folder" "$(jq -cn --arg f "$parent_id" '{folder_id:$f}')"
want_status 200 lifecycle "place notes.md in parent folder"
expect lifecycle "placed folder_id" "$(jq -cn --arg id "$parent_id" '$id')" '.folder_id'

person_api POST "/api/v2/issues/$issue_key/artifacts" '{"name":"deep.md","content":"# Deep\n"}'
want_status 201 lifecycle "upload deep.md"
deep_id="$(jq -r '.artifact.id' "$work/body")"
person_api PUT "/api/v2/artifacts/$deep_id/folder" "$(jq -cn --arg f "$gc_id" '{folder_id:$f}')"
want_status 200 lifecycle "place deep.md in grandchild folder"

# Verify document identity, ref_key, versions and links remained intact.
person_api GET "/api/v2/artifacts/$doc_id"
want_status 200 lifecycle "read moved notes.md"
expect lifecycle "notes.md identity and versions intact" \
  "$(jq -cn --arg id "$doc_id" --arg rk "$doc_ref_key" '{id:$id, ref_key:$rk, version_count:2}')" \
  '{id:.id, ref_key:.ref_key, version_count:.version_count}'

person_api GET "/api/v2/references?to=$(q "dispatch://$issue_key/artifact/$doc_slug")"
want_status 200 lifecycle "read references to moved notes.md"
jq -e --arg cid "$comment_id" '.items[]? | select(.node.kind == "block" and .node.id == ("comment/" + $cid + "#b1"))' "$work/body" >/dev/null ||
  fail lifecycle "references after move" "comment $comment_id missing from references: $(body)"
pass lifecycle "comment link to moved notes.md preserved"

# Delete intermediate folder: only direct children (child + notes.md) reparent to grandparent.
person_api DELETE "/api/v2/folders/$parent_id"
want_status 200 lifecycle "delete parent folder"
expect lifecycle "moved_folders on delete" "$(jq -cn --arg c "$child_id" '[$c]')" '.moved_folders'
expect lifecycle "moved_artifacts on delete" "$(jq -cn --arg d "$doc_id" '[$d]')" '.moved_artifacts'

person_api GET "/api/v2/artifacts/$doc_id/folder"
want_status 200 lifecycle "read notes.md folder after delete"
expect lifecycle "notes.md reparented to grandparent" "$(jq -cn --arg g "$gp_id" '$g')" '.folder_id'

person_api GET "/api/v2/artifacts/$deep_id/folder"
want_status 200 lifecycle "read deep.md folder after delete"
expect lifecycle "deep.md kept in grandchild" "$(jq -cn --arg g "$gc_id" '$g')" '.folder_id'

# Over-bound document (> 1,024 bytes, <= 2,692 bytes): refused 400 INVALID_FOLDER, unchanged placement, no event.
prefix_len=$(( ${#issue_key} + 1 ))
over_slug_len=$(( 1025 - prefix_len ))
over_name="$(jq -rn --argjson n "$over_slug_len" '"a" * $n')"
person_api POST "/api/v2/issues/$issue_key/artifacts" \
  "$(jq -cn --arg n "$over_name" '{name:$n, content:"# Over bound\n"}')"
want_status 201 bound "upload 1025-byte ref_key document"
over_id="$(jq -r '.artifact.id' "$work/body")"
over_slug="$(jq -r '.artifact.slug' "$work/body")"
over_ref_len="$(jq -r '.artifact.ref_key | length' "$work/body")"
[[ "$over_ref_len" == "1025" ]] || fail bound "over-bound ref_key length" "got $over_ref_len, want 1025"

person_api PUT "/api/v2/artifacts/$over_id/folder" "$(jq -cn --arg f "$gp_id" '{folder_id:$f}')"
want_status 400 bound "refuse over-bound move"
expect bound "over-bound refusal code" '"INVALID_FOLDER"' '.code'
err_msg="$(jq -r '.error' "$work/body")"
for needle in "$over_id" "$over_slug" "1025" "1024"; do
  [[ "$err_msg" == *"$needle"* ]] || fail bound "over-bound refusal message" "missing $needle in: $err_msg"
done
pass bound "over-bound refusal names id, slug, 1025 and 1024"

person_api GET "/api/v2/artifacts/$over_id/folder"
want_status 200 bound "read over-bound placement back"
expect bound "over-bound placement stays null" 'null' '.folder_id'

person_api GET "/api/v1/issues/$issue_key/events"
want_status 200 bound "read issue events after refused move"
if jq -e --arg id "$over_id" '.[] | select(.type == "artifact.placed" and .payload.artifact.id == $id)' "$work/body" >/dev/null; then
  fail bound "over-bound event absence" "found artifact.placed event for refused document $over_id"
fi
pass bound "no artifact.placed event written for over-bound refusal"

# Verify the second reader received all five folder event types live on /ws/live.
for ev_type in folder.created folder.renamed folder.moved artifact.placed folder.removed; do
  matched=0
  for _ in $(seq 1 50); do
    if jq -e --arg t "$ev_type" 'select(.type == $t)' "$work/live-events.jsonl" >/dev/null 2>&1; then
      matched=1
      break
    fi
    sleep 0.1
  done
  [[ "$matched" == 1 ]] || fail live "second reader received $ev_type" "not observed in $work/live-events.jsonl"
  pass live "second reader received $ev_type"
done

skip node-mode "owner-mode loader and shared operations transaction are not on main yet; node-mode acceptance sections wait for them"

# Close our test issue cleanly.
person_api PATCH "/api/v1/issues/$issue_key" '{"status":"done","reason":"folders.sh completed"}'
want_status 200 cleanup "close issue $issue_key"
closed[0]=1
pass cleanup "closed issue $issue_key"
