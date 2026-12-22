#!/usr/bin/env bash
# Runs the negative controls of the harness's end-to-end tests. For each control it applies the
# patch controls/<control>.patch to copies of the files it changes, builds a legion from the
# checkout with those copies in their place (go build -overlay), and runs the tests the control
# breaks against that legion. Each run must fail, and with the control's own message.
#
#   packages/daemon/internal/agentsession/e2e/controls.sh [control...]
#
# With no control named it runs every patch under controls/. It needs Go and LEGION_TEST_PG_DSN,
# as the tests do, writes only under a new directory in TMPDIR, and leaves the checkout as it
# found it. Each control's work directory, with its test output, is named in what it prints.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
daemon=$(cd "$here/../../.." && pwd)
root=$(cd "$daemon/../.." && pwd)

# The tests each control must fail, and the messages their failure must hold, separated by |:
# the log must hold each one.
declare -A runs=(
	[authenticate-first-caller]='^TestActorsAcceptance$'
	[bash-interceptor-allows-denials]='^TestBashInterceptorInSession$'
	[bash-interceptor-checks-piped-stdin]='^TestBashInterceptorInSession$'
	[child-mcp-ignores-subset]='^TestChildMCPNarrowing$'
	[child-mcp-offers-unnarrowed-tools]='^TestChildMCPNarrowing$'
	[driver-ignores-gone-executors]='^TestAnExecutorThatIsGoneEndsItsCalls$/^(restarted_without_records|replaced_by_a_new_id)$'
	[driver-ignores-mcp-ends-turn-wildcard]='^TestMCPDefinitionEndsTurn$/^mcp-stdio$'
	[driver-ignores-record]='^TestExecutorReconcile$/^(run|split)$/^a_running_tool_is_attached$'
	[driver-keeps-history]='^TestDriverMemory$'
	[driver-reads-whole-log]='^(TestDriverMemory|TestStepOverhead)$'
	[driver-resends-mcp-driver]='^TestMCPCallMayHaveRun$/^driver_side$'
	[driver-resends-mcp-executor]='^TestMCPCallMayHaveRun$/^executor_side$'
	[driver-sends-http-mcp-to-executor]='^TestMCPPlacement$'
	[driver-tool-user-skips-start-check]='^TestDriverToolUserChecksAtStart$'
	[executor-ignores-lost-records]='^TestAnExecutorThatIsGoneEndsItsCalls$/^records_removed_while_running$'
	[log-permits-every-actor]='^TestActorsAcceptance$'
	[driver-drops-inherited-hooks]='^TestChildKeepsParentHooks$'
	[driver-ignores-hook-deny]='^TestHookBlocks$/^(run|split)$/^deny-path$'
	[driver-loads-workspace-hooks]='^TestHookSources$'
	[driver-repeats-stop-hook]='^TestStopContinuesOnce$'
	[driver-reruns-hook]='^TestHookFactBeforeAct$'
	[executor-ignores-workspace]='^TestHookWorkspaceBinding$'
	[gateway-ignores-forged-hooks]='^TestHookInputCannotForgeInheritance$'
	[gateway-ignores-workspace]='^TestHookWorkspaceBinding$'
	[request-prepends-hook-text]='^TestHookAddsText$'
	[mcp-refreshes-tools-mid-window]='^TestMCPToolListAtWindowBoundary$'
	[mcp-result-skips-chunking]='^TestMCPLargeResult$'
)
declare -A messages=(
	[authenticate-first-caller]="the peer must not read the owner's session"
	[bash-interceptor-allows-denials]='the model received the contents of the refused read|sed target holds "b\n"'
	[bash-interceptor-checks-piped-stdin]='"printf x | cat -": pipeline did not run (hook=deny'
	[child-mcp-ignores-subset]='a child without parent authority was created'
	[child-mcp-offers-unnarrowed-tools]='child MCP tools:'
	[driver-ignores-gone-executors]='the call never ended'
	[driver-ignores-mcp-ends-turn-wildcard]='did not end the turn after its result'
	[driver-ignores-record]="want the tool's own result"
	[driver-keeps-history]='an idle session must cost it nothing'
	[driver-reads-whole-log]='must not grow with the history|a step must read no more as the history grows|a step must cost no more as the history grows'
	[driver-resends-mcp-driver]='the server got 2 requests for one call (TestMCPCallMayHaveRun/driver_side/run)|the server got 2 requests for one call (TestMCPCallMayHaveRun/driver_side/split)'
	[driver-resends-mcp-executor]='the server got 2 requests for one call (TestMCPCallMayHaveRun/executor_side/run)|the server got 2 requests for one call (TestMCPCallMayHaveRun/executor_side/split)'
	[driver-sends-http-mcp-to-executor]="executor received the driver's HTTP server"
	[driver-tool-user-skips-start-check]='opened the log before the tool-user check'
	[executor-ignores-lost-records]='the executor kept running without its records'
	[log-permits-every-actor]="the peer must not read the owner's session"
	[driver-drops-inherited-hooks]='guarded/x.txt exists'
	[driver-ignores-hook-deny]='guarded/x.txt exists'
	[driver-loads-workspace-hooks]='workspace bash call refused'
	[driver-repeats-stop-hook]='Stop hook repeated'
	[driver-reruns-hook]='the hook ran twice'
	[executor-ignores-workspace]='the mismatched workspace let the tool run'
	[gateway-ignores-forged-hooks]='client-sent inherited_hooks was not refused by session/prompt|client-sent inherited_hooks was not refused by _session/steering|client-sent inherited_hooks was not refused by _dev.theorem.legion/submit'
	[gateway-ignores-workspace]='session/new accepted the wrong workspace|workspace method accepted the wrong workspace|workspace request appended 1 workspace_set events'
	[request-prepends-hook-text]='hook text broke the model request prefix'
	[mcp-refreshes-tools-mid-window]='the tool list changed inside the same window'
	[mcp-result-skips-chunking]='model-visible bytes'
)

controls=("$@")
if [ "${#controls[@]}" -eq 0 ]; then
	for patch in "$here"/controls/*.patch; do
		# The executor half is compiled on its own, but exercised with the resend fault.
		[[ "$patch" == */executor-accepts-mcp-resend.patch ]] && continue
		controls+=("$(basename "$patch" .patch)")
	done
fi

failed=0
for control in "${controls[@]}"; do
	patch=$here/controls/$control.patch
	patches=("$patch")
	if [ "$control" = driver-resends-mcp-executor ]; then
		patches+=("$here/controls/executor-accepts-mcp-resend.patch")
	fi
	run=${runs[$control]:?"control $control names no tests to run"}
	IFS='|' read -ra wanted <<<"${messages[$control]}"
	work=$(mktemp -d "${TMPDIR:-/tmp}/harness-control.XXXXXX")
	replace=()
	while IFS= read -r file; do
		mkdir -p "$work/tree/$(dirname "$file")"
		cp "$root/$file" "$work/tree/$file"
		replace+=("\"$root/$file\":\"$work/tree/$file\"")
	done < <(sed -n 's|^+++ b/||p' "${patches[@]}")
	if ! cat "${patches[@]}" | patch --batch --forward --fuzz=0 -p1 -d "$work/tree" >"$work/patch.log" 2>&1; then
		echo "control $control: $patch does not apply ($work/patch.log)"
		failed=1
		continue
	fi
	(
		IFS=,
		printf '{"Replace":{%s}}\n' "${replace[*]}"
	) >"$work/overlay.json"
	if [ "$control" = driver-tool-user-skips-start-check ]; then
		test=(go test -overlay "$work/overlay.json" -count=1 -run "$run" ./cmd/legion)
	else
		if ! (cd "$daemon" && go build -overlay "$work/overlay.json" -o "$work/legion" ./cmd/legion &&
			go build -overlay "$work/overlay.json" -o "$work/legion-toolwrap" ./cmd/legion-toolwrap) >"$work/build.log" 2>&1; then
			echo "control $control: the mutant does not build ($work/build.log)"
			failed=1
			continue
		fi
		test=(env LEGION_HARNESS_E2E_LEGION="$work/legion" LEGION_HARNESS_E2E_TOOLWRAP="$work/legion-toolwrap"
			go test -count=1 -timeout 120m -run "$run" ./internal/agentsession/e2e)
	fi
	if (cd "$daemon" && "${test[@]}") >"$work/test.log" 2>&1; then
		echo "control $control: FAILED: $run passed against the mutant ($work/test.log)"
		failed=1
		continue
	fi
	missing=()
	for message in "${wanted[@]}"; do
		grep -qF -- "$message" "$work/test.log" || missing+=("$message")
	done
	if [ "${#missing[@]}" -gt 0 ]; then
		echo "control $control: FAILED: $run failed against the mutant, but without: ${missing[*]} ($work/test.log)"
		failed=1
		continue
	fi
	echo "control $control: $run failed against the mutant, as it must ($work/test.log):"
	for message in "${wanted[@]}"; do
		grep -F -- "$message" "$work/test.log"
	done
done
exit "$failed"
