#!/usr/bin/env bash
# Runs the negative controls of the MCP client's tests. For each control it applies the patch
# controls/<control>.patch to copies of the files it changes, and runs the tests the control breaks
# with those copies in their place (go test -overlay). Each run must fail, and with the control's
# own message.
#
#   packages/daemon/internal/agentsession/mcpclient/controls.sh [control...]
#
# With no control named it runs every patch under controls/. It needs Go, and LEGION_TEST_PG_DSN
# for the controls of the OAuth tests; it writes only under a new directory in TMPDIR, and leaves
# the checkout as it found it. Each control's work directory, with its test output, is named in
# what it prints.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
daemon=$(cd "$here/../../.." && pwd)
root=$(cd "$daemon/../.." && pwd)

# The tests each control must fail, and the message their failure must hold.
declare -A runs=(
	[call-retries-once]='^TestCallOutcomes$'
	[env-inherited]='^TestStdioProcess$'
	[failed-connect-kept]='^TestFailedConnectIsTriedAgain$'
	[json-answer-capped]='^TestJSONAnswerKeepsItsBytes$'
	[login-uses-metadata-document]='^TestLoginNoRegistration$'
	[meta-subagent-string]='^TestMeta$'
	[no-forced-refresh]='^TestOAuthRefusedTokenRefreshesOnce$'
	[protocol-floor-off]='^TestProtocols$'
	[raw-remarshaled]='^TestCallOutcomes$'
	[request-body-capped]='^TestToolsCall$'
	[reader-reads-tokens]='^TestOAuth$'
	[refresh-without-lock]='^TestOAuthConcurrentRefresh$'
	[timeout-may-have-run]='^TestCallOutcomes$'
)
declare -A messages=(
	[call-retries-once]='block calls, want the one call sent once'
	[env-inherited]="the server's environment is"
	[failed-connect-kept]='want ok from a new connect'
	[json-answer-capped]='they differ'
	[login-uses-metadata-document]='client id metadata document'
	[meta-subagent-string]='subagent is string, want bool'
	[no-forced-refresh]='want ok after one refresh'
	[protocol-floor-off]='want unavailable "protocol 2025-06-18 below 2025-11-25"'
	[raw-remarshaled]='they differ'
	[request-body-capped]='toolsCall of a call longer than maxFrame'
	[reader-reads-tokens]='want the read allowed only to the driver'
	[refresh-without-lock]='at the same time'
	[timeout-may-have-run]='want timeout'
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
	if (cd "$daemon" && go test -count=1 -overlay "$work/overlay.json" ./internal/agentsession/mcpclient -run "$run") >"$work/test.log" 2>&1; then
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
