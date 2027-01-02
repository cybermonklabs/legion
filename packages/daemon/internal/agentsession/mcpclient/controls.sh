#!/usr/bin/env bash
# Runs the negative controls of the MCP client's tests. For each control it applies the patch
# controls/<control>.patch to copies of the files it changes, and runs the tests the control breaks
# with those copies in their place (go test -overlay). Each run must fail, and with the control's
# own message.
#
#   packages/daemon/internal/agentsession/mcpclient/controls.sh [control...]
#
# With no control named it runs every patch under controls/. OAuth needs LEGION_TEST_PG_DSN.
# The stdio credential mutant needs root inside an isolated runner and LEGION_TEST_TOOL_USER
# naming a non-root account. Each control writes only under its new directory in TMPDIR and
# prints the path to its test output.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
daemon=$(cd "$here/../../.." && pwd)
root=$(cd "$daemon/../.." && pwd)

# The tests each control must fail, and the message their failure must hold.
declare -A runs=(
	[bearer-file-read-once]='^TestHTTPAuth$/^bearer_file$'
	[call-retries-once]='^TestCallOutcomes$'
	[call-sent-twice]='^TestACallIsSentOnce$'
	[client-credentials-grant-per-call]='^TestHTTPAuth$/^client_credentials$'
	[env-inherited]='^TestStdioProcess$'
	[failed-connect-kept]='^TestFailedConnectIsTriedAgain$'
	[frame-capped]='^TestLargeAnswerKeepsItsBytes$'
	[headers-dropped]='^TestHTTPAuth$/^headers$'
	[json-answer-capped]='^TestJSONAnswerKeepsItsBytes$'
	[login-uses-metadata-document]='^TestLoginNoRegistration$'
	[meta-subagent-string]='^TestMeta$'
	[login-does-not-put]='^TestHarnessMCPLoginStoresTheTokenListUses$'
	[named-ignores-capture]='^TestNamedRefusal$'
	[no-forced-refresh]='^TestOAuthRefusedTokenRefreshesOnce$'
	[protocol-floor-off]='^TestProtocols$'
	[raw-remarshaled]='^TestCallOutcomes$'
	[redirect-followed]='^TestRedirectedCallIsNotSent$'
	[request-body-capped]='^TestToolsCall$'
	[reader-reads-tokens]='^TestOAuth$'
	[refresh-without-lock]='^TestOAuthConcurrentRefresh$'
	[stdio-inherits-ambient]='^TestStdioCredential$/^ambient_capabilities_stay_with_the_host$'
	[stdio-toolcred-ignored]='^TestStdioCredential$'
	[timeout-may-have-run]='^TestCallOutcomes$'
)
declare -A messages=(
	[bearer-file-read-once]='want the token first, then second'
	[call-retries-once]='block calls, want the one call sent once'
	[call-sent-twice]='the second attempt at the call'
	[client-credentials-grant-per-call]='want one client credentials grant for two calls'
	[env-inherited]="the server's environment is"
	[failed-connect-kept]='want ok from a new connect'
	[frame-capped]='Call of big over http'
	[headers-dropped]="want the spec's header"
	[json-answer-capped]='they differ'
	[login-uses-metadata-document]='client id metadata document'
	[meta-subagent-string]='subagent is string, want bool'
	[login-does-not-put]='mcp_tokens holds 0 rows for the server'
	[named-ignores-capture]='want an error naming the login command'
	[no-forced-refresh]='want an error: refreshed, and not sent again'
	[protocol-floor-off]='want unavailable "protocol 2025-06-18 below 2025-11-25"'
	[raw-remarshaled]='they differ'
	[redirect-followed]='want an error: not sent, no redirect followed'
	[request-body-capped]="toolsCall of a call longer than the SDK's default frame"
	[reader-reads-tokens]='want the read allowed only to the driver'
	[refresh-without-lock]='at the same time'
	[stdio-inherits-ambient]='MCP server inherited host capabilities'
	[stdio-toolcred-ignored]='with ToolCred, cat must not read the credential fixture'
	[timeout-may-have-run]='want timeout'
)
# The package whose tests a control runs, when it is not this one: the login command's test is in
# cmd/legion-harness.
declare -A packages=(
	[login-does-not-put]='./cmd/legion-harness'
)

controls=("$@")
if [ "${#controls[@]}" -eq 0 ]; then
	for patch in "$here"/controls/*.patch; do
		controls+=("$(basename "$patch" .patch)")
	done
fi

failed=0
for control in "${controls[@]}"; do
	patch=$here/controls/$control.patch
	run=${runs[$control]:?"control $control names no tests to run"}
	message=${messages[$control]}
	if [[ $control == stdio-* && ( $EUID != 0 || -z ${LEGION_TEST_TOOL_USER:-} ) ]]; then
		echo "control $control: run as root inside an isolated runner with LEGION_TEST_TOOL_USER set" >&2
		failed=1
		continue
	fi
	package=${packages[$control]:-./internal/agentsession/mcpclient}
	work=$(mktemp -d "${TMPDIR:-/tmp}/mcpclient-control.XXXXXX")
	replace=()
	while IFS= read -r file; do
		mkdir -p "$work/tree/$(dirname "$file")"
		cp "$root/$file" "$work/tree/$file"
		replace+=("\"$root/$file\":\"$work/tree/$file\"")
	done < <(sed -n 's|^+++ b/||p' "$patch")
	if ! patch --batch --forward --fuzz=0 -p1 -d "$work/tree" <"$patch" >"$work/patch.log" 2>&1; then
		echo "control $control: $patch does not apply ($work/patch.log)"
		failed=1
		continue
	fi
	(
		IFS=,
		printf '{"Replace":{%s}}\n' "${replace[*]}"
	) >"$work/overlay.json"
	if (cd "$daemon" && go test -count=1 -overlay "$work/overlay.json" "$package" -run "$run") >"$work/test.log" 2>&1; then
		echo "control $control: $run passed against the mutant ($work/test.log)"
		failed=1
	elif ! grep -qF -- "$message" "$work/test.log"; then
		echo "control $control: $run failed without \"$message\" ($work/test.log)"
		failed=1
	else
		echo "control $control: $run failed as it must ($work/test.log)"
	fi
done
exit "$failed"
