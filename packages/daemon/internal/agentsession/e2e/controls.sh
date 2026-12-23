#!/usr/bin/env bash
# Applies each control's patches to private copies of the changed files. End-to-end controls
# build Legion with those copies (go build -overlay); driver and CLI tests use go test -overlay.
# Each control must fail with all of its expected messages.
#
#   packages/daemon/internal/agentsession/e2e/controls.sh [control...]
#
# With no control named it runs every registered control. It needs Go and LEGION_TEST_PG_DSN,
# as the tests do, writes only under a new directory in TMPDIR, and leaves the checkout as it
# found it. Each control's work directory, with its test output, is named in what it prints.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
daemon=$(cd "$here/../../.." && pwd)
root=$(cd "$daemon/../.." && pwd)

# The tests each control must fail, and the messages their failure must hold, separated by |:
# the log must hold each one.
declare -A runs=(
	[accept-ineffective-shake]='^TestAcceptedInputsStaySendable$/^(run|split)$/^shake_leaves_the_request_too_large$'
	[accept-oversized-prompt]='^TestAcceptedInputsStaySendable$/^(run|split)$/^unshrinkable_text$'
	[authenticate-first-caller]='^TestActorsAcceptance$'
	[bash-interceptor-allows-denials]='^TestBashInterceptorInSession$'
	[bash-interceptor-checks-piped-stdin]='^TestBashInterceptorInSession$'
	[child-mcp-ignores-subset]='^TestChildMCPNarrowing$'
	[child-mcp-offers-unnarrowed-tools]='^TestChildMCPNarrowing$'
	[driver-ignores-gone-executors]='^TestAnExecutorThatIsGoneEndsItsCalls$/^(restarted_without_records|replaced_by_a_new_id)$'
	[driver-ignores-mcp-ends-turn-wildcard]='^TestMCPDefinitionEndsTurn$/^mcp-stdio$'
	[driver-ignores-record]='^TestExecutorReconcile$/^(run|split)$/^a_running_tool_is_attached$'
	[driver-keeps-history]='^TestDriverMemory$'
	[driver-loads-whole-history]='^TestDriverMemory$'
	[driver-reads-whole-log]='^(TestDriverMemory|TestStepOverhead)$'
	[driver-resends-mcp-driver]='^TestMCPCallMayHaveRun$/^driver_side$'
	[driver-resends-mcp-executor]='^TestMCPCallMayHaveRun$/^executor_side$'
	[driver-sends-http-mcp-to-executor]='^TestMCPPlacement$'
	[driver-tool-user-skips-start-check]='^TestDriverToolUserChecksAtStart$'
	[executor-ignores-lost-records]='^TestAnExecutorThatIsGoneEndsItsCalls$/^records_removed_while_running$'
	[fail-when-no-compaction-fits]='^TestAcceptedInputsStaySendable$/^(run|split)$/^no_compaction_fits_the_first_route$'
	[ignore-anthropic-many-image-limit]='^TestAcceptedInputsStaySendable$/^(run|split)$/^Anthropic_many-image_history$'
	[ignore-fallback-image-tokens]='^TestAcceptedInputsStaySendable$/^(run|split)$/^fallback_uses_its_own_image_token_cost$'
	[ignore-provider-image-budgets]='^TestAcceptedInputsStaySendable$/^(run|split)$/^provider_(image_count|request_bytes)_across_turns$'
	[ignore-route-image-limits]='^TestAcceptedInputsStaySendable$/^(run|split)$/^(plain|limited)$'
	[ignore-summary-output-tokens]='^TestAcceptedInputsStaySendable$/^(run|split)$/^summary_leaves_room_for_output$'
	[ignore-summary-size]='^TestAcceptedInputsStaySendable$/^(run|split)$/^summary_fits_the_larger_fallback$'
	[ignore-tool-tokens]='^TestAcceptedInputsStaySendable$/^(run|split)$/^tools_count_toward_(the_model_window|compaction)$'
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
	[window-keeps-old-authority]='^TestDefinitionReloadPublishesItsOwnAuthority$'
	[window-switches-while-busy]='^TestDefinitionReloadPublishesItsOwnAuthority$'
	[window-replays-old-hooks]='^TestDefinitionReloadRecoveryKeepsHookHistory$'
	[recovered-setup-omits-definition]='^TestDefinitionRecordedAfterSetupRecovers$'
	[opening-checkpoint-consumes-compaction]='^TestDefinitionRecoveryPreservesRequestedCompaction$'
	[failed-setup-starts-mcp]='^TestDefinitionRecordedAfterSetupRecovers$'
	[replay-drops-skipped-compaction]='^TestReplayAnswersSkippedInitialCompaction$'
	[recovery-skips-invalidated-compaction]='^TestRecoveryRetriesCompactionWithUnansweredInput$'
	[pinned-setup-hides-mcp]='^TestPinnedDefinitionKeepsMCPToolsAfterSetupRecovers$'
	[unreadable-definition-offers-bundle-mcp]='^TestUnreadableDefinitionDoesNotOfferBundleMCP$'
	[mcp-result-skips-chunking]='^TestMCPLargeResult$'
	[loader-reads-and-discards-older]='^TestDriverMemory$'
	[measure-tail-by-index]='^TestMeteredSizeCountsInputCommittedDuringTheCall$'
	[treat-all-images-as-wide]='^TestAcceptedInputsStaySendable$/^(run|split)$/^Anthropic_small_images_past_twenty$'
	[unbound-summary-transcript]='^TestAcceptedInputsStaySendable$/^(run|split)$/^summary_bounds_the_covered_transcript$'
)
declare -A messages=(
	[accept-ineffective-shake]='prompt 2 ended context_overflow|no soft checkpoint kept the session sendable'
	[accept-oversized-prompt]='want prompt_too_large|refused prompt committed|Code:context_overflow'
	[authenticate-first-caller]="the peer must not read the owner's session"
	[bash-interceptor-allows-denials]='the model received the contents of the refused read|sed target holds "b\n"'
	[bash-interceptor-checks-piped-stdin]='pipeline did not run (hook=deny'
	[child-mcp-ignores-subset]='a child without parent authority was created'
	[child-mcp-offers-unnarrowed-tools]='child MCP tools:'
	[driver-ignores-gone-executors]='the call never ended'
	[driver-ignores-mcp-ends-turn-wildcard]='did not end the turn after its result'
	[driver-ignores-record]="want the tool's own result"
	[driver-keeps-history]='an idle session must cost it nothing'
	[driver-loads-whole-history]="a held turn's memory must not grow with the history behind its checkpoint|200MiB: resume must read only from the newest checkpoint|resume read an event from before the newest checkpoint"
	[driver-reads-whole-log]='must not grow with the history|a step must read no more as the history grows|a step must cost no more as the history grows'
	[driver-resends-mcp-driver]='the server got 2 requests for one call (TestMCPCallMayHaveRun/driver_side/run)|the server got 2 requests for one call (TestMCPCallMayHaveRun/driver_side/split)'
	[driver-resends-mcp-executor]='the server got 2 requests for one call (TestMCPCallMayHaveRun/executor_side/run)|the server got 2 requests for one call (TestMCPCallMayHaveRun/executor_side/split)'
	[driver-sends-http-mcp-to-executor]="executor received the driver's HTTP server"
	[driver-tool-user-skips-start-check]='opened the log before the tool-user check'
	[executor-ignores-lost-records]='the executor kept running without its records'
	[fail-when-no-compaction-fits]='prompt 2 ended context_overflow'
	[ignore-anthropic-many-image-limit]='image 21 ended|Code:provider_error|an image exceeds 3000 pixels in a many-image request'
	[ignore-fallback-image-tokens]='image fallback ended context_overflow on "image-window"'
	[ignore-provider-image-budgets]='third request had 101 images|large image 4 ended provider_error|provider request byte limit exceeded'
	[ignore-route-image-limits]='model received 2 images, want 0|model received 2 images, want 1|Code:provider_error'
	[ignore-summary-output-tokens]='prompt 2 ended context_overflow|soft compaction: no model wrote the summary: context_overflow'
	[ignore-summary-size]='prompt 2 ended context_overflow|no soft checkpoint kept the session sendable'
	[ignore-tool-tokens]='request with image=false ended context_overflow|request with image=true ended context_overflow|prompt 2 ended context_overflow'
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
	[window-keeps-old-authority]='replacement window used stale hook authority in TestDefinitionReloadPublishesItsOwnAuthority/run|replacement window used stale hook authority in TestDefinitionReloadPublishesItsOwnAuthority/split'
	[window-switches-while-busy]='busy checkpoint switched deployment authority in TestDefinitionReloadPublishesItsOwnAuthority/run|busy checkpoint switched deployment authority in TestDefinitionReloadPublishesItsOwnAuthority/split'
	[window-replays-old-hooks]='recovery replayed a settled hook in TestDefinitionReloadRecoveryKeepsHookHistory/run|recovery replayed a settled hook in TestDefinitionReloadRecoveryKeepsHookHistory/split'
	[recovered-setup-omits-definition]='recovered setup called the model without recording its definition in TestDefinitionRecordedAfterSetupRecovers/run|recovered setup called the model without recording its definition in TestDefinitionRecordedAfterSetupRecovers/split'
	[opening-checkpoint-consumes-compaction]='opening checkpoint made recovery skip the requested compaction in TestDefinitionRecoveryPreservesRequestedCompaction/run|opening checkpoint made recovery skip the requested compaction in TestDefinitionRecoveryPreservesRequestedCompaction/split|recovered setup lost a requested compaction in TestDefinitionRecoveryPreservesRequestedCompaction/run: pending=true, compacted after restart=false|recovered setup lost a requested compaction in TestDefinitionRecoveryPreservesRequestedCompaction/split: pending=true, compacted after restart=false'
	[failed-setup-starts-mcp]='failed setup started an MCP server in TestDefinitionRecordedAfterSetupRecovers/run|failed setup started an MCP server in TestDefinitionRecordedAfterSetupRecovers/split'
	[replay-drops-skipped-compaction]='replay did not settle a skipped compaction in TestReplayAnswersSkippedInitialCompaction/run/no_prompt|replay did not settle a skipped compaction in TestReplayAnswersSkippedInitialCompaction/split/no_prompt|replay did not settle a skipped compaction in TestReplayAnswersSkippedInitialCompaction/run/compact_first|replay did not settle a skipped compaction in TestReplayAnswersSkippedInitialCompaction/split/compact_first'
	[recovery-skips-invalidated-compaction]='recovery skipped an invalidated compaction in TestRecoveryRetriesCompactionWithUnansweredInput/run: nothing_to_compact|recovery skipped an invalidated compaction in TestRecoveryRetriesCompactionWithUnansweredInput/split: nothing_to_compact'
	[pinned-setup-hides-mcp]='recovered pinned setup hid its MCP tool in TestPinnedDefinitionKeepsMCPToolsAfterSetupRecovers/run|recovered pinned setup hid its MCP tool in TestPinnedDefinitionKeepsMCPToolsAfterSetupRecovers/split'
	[unreadable-definition-offers-bundle-mcp]='unreadable definition offered deployment MCP in TestUnreadableDefinitionDoesNotOfferBundleMCP/run: tools=[mcp__deployment__echo], servers=1|unreadable definition offered deployment MCP in TestUnreadableDefinitionDoesNotOfferBundleMCP/split: tools=[mcp__deployment__echo], servers=1'
	[mcp-result-skips-chunking]='model-visible bytes'
	[loader-reads-and-discards-older]='resume read an event from before the newest checkpoint'
	[measure-tail-by-index]='the metering-gap request went to "small", want big'
	[treat-all-images-as-wide]='the 21st small-image request carried 20 images'
	[unbound-summary-transcript]='prompt 2 ended context_overflow|no soft checkpoint kept the session sendable'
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
	case "$control" in
	driver-tool-user-skips-start-check)
		test=(go test -overlay "$work/overlay.json" -count=1 -run "$run" ./cmd/legion)
		;;
	measure-tail-by-index)
		test=(go test -overlay "$work/overlay.json" -count=1 -timeout 120m -run "$run" ./internal/agentsession/driver)
		;;
	*)
		# The tests pass the toolwrap built from the same overlay to --toolwrap.
		if ! (cd "$daemon" && go build -overlay "$work/overlay.json" -o "$work/legion" ./cmd/legion &&
			go build -overlay "$work/overlay.json" -o "$work/legion-toolwrap" ./cmd/legion-toolwrap) >"$work/build.log" 2>&1; then
			echo "control $control: the mutant does not build ($work/build.log)"
			failed=1
			continue
		fi
		test=(env LEGION_HARNESS_E2E_LEGION="$work/legion" LEGION_HARNESS_E2E_TOOLWRAP="$work/legion-toolwrap"
			go test -count=1 -timeout 120m -run "$run")
		# The footprint test also calls the loader directly to see its store-boundary counters.
		case "$control" in
			driver-loads-whole-history|loader-reads-and-discards-older) test+=(-overlay "$work/overlay.json") ;;
		esac
		test+=(./internal/agentsession/e2e)
		;;
	esac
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
