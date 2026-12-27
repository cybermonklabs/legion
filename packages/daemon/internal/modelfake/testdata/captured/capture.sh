#!/usr/bin/env bash
# capture.sh records model gateway responses for the stand-in. See README.md for the captures.
# Run it on a Google Compute Engine VM that can reach the gateway, with an attached service
# account the gateway accepts for these requests. Set GATEWAY to the installation's HTTPS base
# address without a trailing slash. Set AUDIENCE to the audience that installation expects in
# Google VM identity tokens.
#
# No key exists on this path. Each request's credential is the VM's Google identity token, fetched
# from the metadata server inside that request's own pipe: it is never printed, never written to a
# file and never an argument of a process. A token lasts an hour, and each request fetches its own.
#
# Each answer's body goes to the file named by the call. The manifest records the status and
# Content-Type, not the headers. The script replaces the gateway's OpenAI safety_identifier
# (redact_account) and the UUIDs in the web search result (redact_blob_uuids).
set -euo pipefail

: "${GATEWAY:?GATEWAY names no gateway address}"
: "${AUDIENCE:?AUDIENCE names no audience of the identity tokens the gateway takes}"

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly here
readonly metadata=http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity
readonly manifest=$here/manifest.tsv

# capture FILE REQUEST PATH TOKEN_AUDIENCE [CURL_OPTION...] sends requests/REQUEST.json to
# $GATEWAY$PATH with an identity token of TOKEN_AUDIENCE, keeps the answer's body in FILE and adds
# FILE's line to manifest.tsv: its status, its Content-Type and its request.
capture() {
	local file=$1 request=$2 path=$3 audience=$4
	shift 4
	local meta
	meta=$(printf 'Authorization: Bearer %s\n' "$(curl -fsS -H 'Metadata-Flavor: Google' "$metadata?audience=$audience&format=full")" |
		curl -sS -m 300 -H @- -H 'Content-Type: application/json' "$@" \
			--data-binary "@$here/requests/$request.json" -o "$here/$file" \
			-w '%{http_code}\t%{content_type}' "$GATEWAY$path")
	printf '%s\t%s\trequests/%s.json\n' "$file" "$meta" "$request" >>"$manifest"
	printf '%s\t%s\n' "$file" "$meta"
}

# redact_account FILE replaces each `safety_identifier` in FILE with `example-safety-identifier`.
# This value names the gateway's account at OpenAI and is not part of the response shape.
redact_account() {
	sed -i -E 's/"safety_identifier":"[^"]*"/"safety_identifier":"example-safety-identifier"/g' "$here/$1"
}

# redact_blob_uuids FILE replaces, in FILE, the UUID that each `encrypted_content` and
# `encrypted_index` of a web search carries in plain text inside its base64 (a protobuf header)
# with a made-up one of the same length, 00000000-0000-4000-8000-000000000000, so each blob
# stays well formed. The blobs are kept for response shape comparisons, not for replay.
redact_blob_uuids() {
	local file=$here/$1 blob fixed
	while IFS= read -r blob; do
		fixed=$(printf '%s' "$blob" | base64 -d |
			LC_ALL=C sed -E 's/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/00000000-0000-4000-8000-000000000000/g' |
			base64 -w0)
		# A base64 text holds no character a basic sed pattern or replacement reads specially.
		sed -i "s|$blob|$fixed|g" "$file"
	done < <(jq -r '.. | objects | (.encrypted_content?, .encrypted_index?) | strings' "$file" | sort -u)
}

printf 'file\tstatus\tcontent_type\trequest\n' >"$manifest"

anthropic=(-H 'anthropic-version: 2023-06-01')
capture anthropic-text.sse anthropic-text /v1/messages "$AUDIENCE" "${anthropic[@]}"
capture anthropic-tool-use.sse anthropic-tool-use /v1/messages "$AUDIENCE" "${anthropic[@]}"
capture anthropic-thinking.sse anthropic-thinking /v1/messages "$AUDIENCE" "${anthropic[@]}"
capture anthropic-web-search.json anthropic-web-search /v1/messages "$AUDIENCE" "${anthropic[@]}"
# A forced tool choice, which the gateway refuses for this model with a 400.
capture anthropic-tool-use-forced.json anthropic-tool-use-forced /v1/messages "$AUDIENCE" "${anthropic[@]}"
# The gateway must refuse this request because the token has a different audience.
capture anthropic-error-401.json anthropic-text /v1/messages https://api.anthropic.com "${anthropic[@]}"

capture responses-function-call.sse responses-function-call /v1/responses "$AUDIENCE"
capture responses-reasoning-text.sse responses-reasoning-text /v1/responses "$AUDIENCE"

capture chat-tool-calls.sse chat-tool-calls /v1/chat/completions "$AUDIENCE"
capture chat-text.sse chat-text /v1/chat/completions "$AUDIENCE"
# A forced call whose output bound the reasoning spends: the gateway's end of a response cut there.
capture responses-incomplete.sse responses-incomplete /v1/responses "$AUDIENCE"
# A forced call that the output bound cuts inside its arguments, after a short reasoning item.
capture responses-cut-function-call.sse responses-cut-function-call /v1/responses "$AUDIENCE"

redact_account responses-function-call.sse
redact_account responses-reasoning-text.sse
redact_account responses-incomplete.sse
redact_account responses-cut-function-call.sse
redact_blob_uuids anthropic-web-search.json
