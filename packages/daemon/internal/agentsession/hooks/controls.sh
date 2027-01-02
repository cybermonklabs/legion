#!/usr/bin/env bash
# Runs the negative controls of the hook engine's tests. For each control it applies the patch
# controls/<control>.patch to copies of the files it changes, and runs the tests the control breaks
# with those copies in their place (go test -overlay). Each run must fail, and with the control's
# own message.
#
#   packages/daemon/internal/agentsession/hooks/controls.sh [control...]
#
# With no control named it runs every patch under controls/. It needs Go, writes only under a new
# directory in TMPDIR, and leaves the checkout as it found it. Each control's work directory, with
# its test output, is named in what it prints.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
daemon=$(cd "$here/../../.." && pwd)
root=$(cd "$daemon/../.." && pwd)

# The package and the tests each control must fail, and the message their failure must hold.
declare -A packages=(
	[cli-exits-0-on-deny]=./cmd/legion-harness
)
declare -A runs=(
	[cli-exits-0-on-deny]='^TestHarnessHooksRunPrintsEachHooksDecisionAndExitsByTheCombinedOne$'
	[combine-denies-alone-only]='^TestCombine$'
	[gohook-ignores-exit]='^TestGoHook$'
	[input-escapes-html]='^TestInputShape$'
	[input-session-id-is-own]='^TestInputShape$'
	[match-without-aliases]='^TestMatch$'
	[matcher-group-unknown-ignored]='^TestMatcherGroupRefusesUnknownKey$'
	[parse-skips-if]='^TestParseHooks$'
	[posttooluse-ignores-block]='^TestParseTable$'
	[pretooluse-fails-open]='^(TestParseTable|TestRunMissingCommand)$'
	[run-inherits-environment]='^TestRunEnvironment$'
	[run-kills-leader-only]='^TestRunDeadline$'
	[schema-mapping-drifts]='^TestToolInputCoversSchemas$'
	[timeout-uncapped]='^TestTimeoutCap$'
)
declare -A messages=(
	[cli-exits-0-on-deny]="want the first hook's deny"
	[combine-denies-alone-only]='allow, deny, failed:'
	[gohook-ignores-exit]='want the same denial'
	[input-escapes-html]="want \"command\":\"ls && echo x > f\""
	[input-session-id-is-own]='session_id = '
	[match-without-aliases]='matcher "Edit|Write" matches'
	[matcher-group-unknown-ignored]='matcher group did not refuse unknown key hook'
	[parse-skips-if]='the refusal does not name "PreToolUse[0].hooks[0]: if"'
	[posttooluse-ignores-block]='want a failure with verdict none and context starting "failed: '
	[pretooluse-fails-open]='want status failed, verdict deny'
	[run-inherits-environment]="the hook's environment is"
	[run-kills-leader-only]="is still running after the hook's deadline"
	[schema-mapping-drifts]='hook mapping for "stale_tool" has no tool in the registry'
	[timeout-uncapped]='timeouts = '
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
	package=${packages[$control]:-./internal/agentsession/hooks}
	work=$(mktemp -d "${TMPDIR:-/tmp}/hooks-control.XXXXXX")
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
