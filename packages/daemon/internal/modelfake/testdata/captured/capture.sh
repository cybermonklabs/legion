#!/usr/bin/env bash
# capture.sh records model gateway responses for the stand-in. See README.md for the captures.
# Run it on a Google Compute Engine VM that can reach the gateway, with an attached service
# account the gateway accepts for these requests. Set GATEWAY to the installation's HTTPS base
# address without a trailing slash. Set AUDIENCE to the expected Google VM token audience,
# encoded if needed as one URL query value. Use the disposable capture procedure in README.md.
#
# Each request fetches its own Google VM identity token. The script passes it to curl on
# standard input and keeps it out of output, files, the environment and process arguments.
#
# Each answer's body goes to the file named by the call. The manifest records the status and
# Content-Type, not the headers. The script replaces the gateway's OpenAI safety_identifier
# (redact_account) and the UUIDs in the web search result (redact_blob_uuids).
set +x +a
set -euo pipefail
unset SSLKEYLOGFILE

: "${GATEWAY:?GATEWAY names no gateway address}"
: "${AUDIENCE:?AUDIENCE names no audience of the identity tokens the gateway takes}"

if [[ $GATEWAY != https://?* || $GATEWAY == *[[:space:]]* ]]; then
	printf 'capture.sh: GATEWAY must be an HTTPS URL\n' >&2
	exit 1
fi

for tool in curl jq sed base64 dirname mktemp; do
	command -v "$tool" >/dev/null || { printf 'capture.sh: %s is required\n' "$tool" >&2; exit 1; }
done

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
readonly here
readonly metadata=http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity
readonly manifest=$here/manifest.tsv

# Use an empty curl configuration so operator settings cannot turn on request tracing.
curl_home=$(mktemp -d "$here/.capture-curl.XXXXXXXX")
: >"$curl_home/.curlrc"
readonly curl_home

readonly metadata_trailer=$'\n''200:+([0-9])'
readonly identity_token_shape='+([A-Za-z0-9_-]).+([A-Za-z0-9_-]).+([A-Za-z0-9_-])'

# capture FILE REQUEST PATH TOKEN_AUDIENCE [CURL_OPTION...] sends requests/REQUEST.json to
# $GATEWAY$PATH with an identity token of TOKEN_AUDIENCE, keeps the answer's body in FILE and adds
# FILE's line to manifest.tsv: its status, its Content-Type and its request.
capture() {
	local file=$1 request=$2 path=$3 audience=$4
	shift 4
	local meta metadata_bytes LC_ALL=C
	local +x metadata_reply capture_token
	# Append status and size so command substitution does not trim trailing body newlines.
	{
		metadata_reply=$(CURL_HOME="$curl_home" curl -fsS --noproxy '*' --globoff \
			-H 'Metadata-Flavor: Google' -w '\n%{http_code}:%{size_download}' \
			"$metadata?audience=$audience&format=full")
	} 2>/dev/null || {
		local status=$?
		printf 'capture.sh: identity token request failed for %s (curl exit %s)\n' "$file" "$status" >&2
		return "$status"
	}
	if [[ $metadata_reply != *$metadata_trailer ]]; then
		printf 'capture.sh: identity token lookup requires HTTP 200 for %s\n' "$file" >&2
		return 1
	fi
	metadata_bytes=${metadata_reply##*:}
	capture_token=${metadata_reply%$'\n'*}
	if [[ ${#capture_token} != "$metadata_bytes" ||
		$capture_token != $identity_token_shape ]]; then
		printf 'capture.sh: identity token response has an invalid body for %s\n' "$file" >&2
		return 1
	fi
	meta=$(builtin printf 'Authorization: Bearer %s\n' "$capture_token" |
		CURL_HOME="$curl_home" curl -sS --proto '=https' --globoff -m 300 -H @- -H 'Content-Type: application/json' "$@" \
			--data-binary "@$here/requests/$request.json" -o "$here/$file" \
			-w '%{http_code}\t%{content_type}' "$GATEWAY$path") || return
	printf '%s\t%s\trequests/%s.json\n' "$file" "$meta" "$request" >>"$manifest"
	printf '%s\t%s\n' "$file" "$meta"
}

# Scan complete string tokens and object boundaries before parsing can discard duplicate keys.
readonly json_record_filter='
	def json_string: "\"(?:[^\"\\\\]|\\\\.)*\"";

	def json_record:
		. as $raw
		| reduce (match(json_string + "(?:[ \t\r\n]*:)?|[{}]"; "g") | .string) as $token
			([];
			 if $token == "{" then . + [{}]
			 elif $token == "}" then .[:-1]
			 elif ($token | endswith(":")) then
				($token | sub("[ \t\r\n]*:$"; "") | fromjson) as $key
				| if (.[-1] | has($key)) then error("duplicate JSON key")
				  else .[-1][$key] = true end
			 else . end)
		| $raw | fromjson
		| if type == "object" then . else error("expected one JSON object") end;
'

readonly sse_record_filter='
	def check_response_line_lengths:
		if any(split("\n")[]; utf8bytelength >= (32 * 1024 * 1024))
		then error("SSE line exceeds Responses decoder buffer") else . end;

	def data_lines: [split("\n")[] | select(. == "data" or startswith("data:"))];

	def response_terminator: test("\\A\\p{White_Space}*\\[DONE\\]\\p{White_Space}*\\z");

	def safety_identifiers: .[] | .. | objects | .safety_identifier;

	def capture_events:
		check_response_line_lengths
		# A byte-order mark changes the field name or makes the decoded JSON invalid.
		| if test("(^|\n)(data:[ \t]*)?\uFEFF") then error("unsupported SSE byte-order mark") else . end
		| gsub("\r\n"; "\n")
		| if contains("\r") then error("unsupported SSE line ending") else . end
		| split("\n\n")
		| if (.[-1] | data_lines | length) > 0 then error("unterminated SSE data event") else . end
		| [.[] | data_lines
		   | if length == 0 then empty
		     elif length != 1 or .[0] == "data" then error("expected one data line per event")
		     else .[0] | sub("^data:[ \t]*"; "") end]
		| if any(.[:-1][]; response_terminator) then error("data after SSE terminator") else . end
		| map(select(response_terminator | not) | json_record)
		| if length > 0 then . else error("expected SSE JSON records") end;
'

readonly redaction_filter='
	def replace_members(replacement):
		json_string as $string
		| gsub("(?<key>" + $string + ")(?<separator>[ \t\r\n]*:[ \t\r\n]*)(?<value>" + $string + ")|(?<literal>" + $string + ")";
			if .key == null then .literal else .key + .separator + replacement end);

	def redact_accounts:
		gsub("(?<prefix>\\A|\n)(?<line>data:[^\r\n]*)";
			.prefix + (.line | replace_members(
				if (.key | fromjson) == "safety_identifier" then "\"example-safety-identifier\"" else .value end)));

	def redact_opaque($before; $after):
		replace_members(
			(.key | fromjson) as $key
			| if ($key == "encrypted_content" or $key == "encrypted_index") and (.value | fromjson) == $before
			  then ($after | tojson) else .value end);
'

# Compare jq's raw input to the original bytes and keep its trailing line endings in Bash.
rewrite_capture() {
	local file=$1
	local +x raw= rewritten
	if IFS= read -r -d '' raw <"$file" || [[ -z $raw ]]; then
		printf 'capture.sh: could not read response text in %s\n' "${file##*/}" >&2
		return 1
	fi
	rewritten=$(builtin printf '%s\n%s\n%s' "$2" "$3" "$raw" |
		jq -Rrsej "$json_record_filter $sse_record_filter $redaction_filter"'
			index("\n") as $first | .[:$first] as $before | .[$first + 1:]
			| index("\n") as $second | .[:$second] as $after | .[$second + 1:] as $raw
			| $raw, "\u001e", ($raw | '"$4"'), "\u001e"
		' 2>/dev/null) || {
		printf 'capture.sh: could not redact response text in %s\n' "${file##*/}" >&2
		return 1
	}
	if [[ $rewritten != "$raw"$'\x1e'*$'\x1e' ]]; then
		printf 'capture.sh: could not preserve response bytes in %s\n' "${file##*/}" >&2
		return 1
	fi
	local LC_ALL=C
	rewritten=${rewritten:$(( ${#raw} + 1 ))}
	builtin printf '%s' "${rewritten%$'\x1e'}" >"$file"
}

# redact_account FILE replaces string `safety_identifier` values with `example-safety-identifier`.
# This value names the gateway's account at OpenAI and is not part of the response shape.
redact_account() {
	local file=$here/$1
	jq -Rse "$json_record_filter $sse_record_filter"'
		capture_events | all(safety_identifiers; type | . == "null" or . == "string")
	' "$file" >/dev/null 2>&1 || {
		printf 'capture.sh: invalid or ambiguous Response events in %s\n' "$1" >&2
		return 1
	}
	rewrite_capture "$file" '' '' 'redact_accounts | check_response_line_lengths' || return
	jq -Rse "$json_record_filter $sse_record_filter"'
		capture_events | all(safety_identifiers; . == null or . == "example-safety-identifier")
	' "$file" >/dev/null 2>&1 || {
		printf 'capture.sh: could not verify account redaction in %s\n' "$1" >&2
		return 1
	}
}

read_encrypted_blobs() {
	jq -Rers "$json_record_filter"'
		json_record
		| [.. | objects | to_entries[]
		   | select(.key == "encrypted_content" or .key == "encrypted_index")
		   | .value | if type == "string" and test("\\A[A-Za-z0-9+/]+={0,2}\\z") then .
		              else error("expected base64") end]
		| unique | join("\n")
	' "$1" 2>/dev/null || {
		printf 'capture.sh: could not read opaque payloads in %s\n' "${1##*/}" >&2
		return 1
	}
}

redact_uuid() {
	builtin printf '%s' "$1" | base64 -d |
		LC_ALL=C sed -E 's/[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}/00000000-0000-4000-8000-000000000000/g' |
		base64 -w0
}

# redact_blob_uuids FILE replaces, in FILE, the UUID that each `encrypted_content` and
# `encrypted_index` of a web search carries in plain text inside its base64 (a protobuf header)
# with a made-up one of the same length, 00000000-0000-4000-8000-000000000000, so each blob
# stays well formed. The blobs are kept for response shape comparisons, not for replay.
redact_blob_uuids() {
	local file=$here/$1
	local +x blobs blob fixed
	blobs=$(read_encrypted_blobs "$file") || return
	[[ -n $blobs ]] || return 0
	while IFS= read -r blob; do
		fixed=$(redact_uuid "$blob") || return
		if [[ $fixed != "$blob" ]]; then
			rewrite_capture "$file" "$blob" "$fixed" 'redact_opaque($before; $after)' || return
		fi
	done <<< "$blobs"

	blobs=$(read_encrypted_blobs "$file") || return
	while IFS= read -r blob; do
		fixed=$(redact_uuid "$blob") || return
		if [[ $fixed != "$blob" ]]; then
			printf 'capture.sh: UUID redaction did not replace all values in %s\n' "$1" >&2
			return 1
		fi
	done <<< "$blobs"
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
