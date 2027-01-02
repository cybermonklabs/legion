#!/usr/bin/env bash
# Each control applies its patches to private copies, then runs the affected test with
# the mutated standalone harness or Go package. All expected diagnostics must appear.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
daemon=$(cd "$here/../../.." && pwd)
root=$(cd "$daemon/../.." && pwd)

declare -A runs=(
	[accept-ineffective-shake]='^TestAShakeThatLeavesTheRequestTooLargeFallsThrough$'
	[accept-unshrinking-shake]='^TestAnAutomaticCompactionShrinksTheRequestOrWritesNothing$'
	[accept-oversized-prompt]='^TestAcceptedInputsStaySendable$/^(run|split)$/^unshrinkable_text$'
	[authenticate-first-caller]='^TestActorsAcceptance$'
	[bash-interceptor-allows-denials]='^TestBashInterceptorInSession$'
	[bash-interceptor-checks-piped-stdin]='^TestBashInterceptorInSession$'
	[child-mcp-ignores-subset]='^TestChildMCPNarrowing$'
	[child-mcp-offers-unnarrowed-tools]='^TestChildMCPNarrowing$'
	[driver-drops-bundle-hooks]='^TestFreshChildKeepsBundleHooks$'
	[driver-ignores-gone-executors]='^TestAnExecutorThatIsGoneEndsItsCalls$/^(restarted_without_records|replaced_by_a_new_id)$'
	[driver-ignores-mcp-ends-turn-wildcard]='^TestMCPDefinitionEndsTurn$/^mcp-stdio$'
	[driver-ignores-record]='^TestExecutorReconcile$/^(run|split)$/^a_running_tool_is_attached$'
	[driver-keeps-history]='^TestDriverMemoryTurns(Run|Split)$'
	[driver-loads-whole-history]='^TestDriverMemoryCheckpointHistory(Run|Split)$'
	[driver-resends-mcp-driver]='^TestMCPCallMayHaveRun$/^driver_side$'
	[driver-resends-mcp-executor]='^TestMCPCallMayHaveRun$/^executor_side$'
	[driver-sends-http-mcp-to-executor]='^TestMCPPlacement$'
	[driver-tool-user-skips-start-check]='^TestDriverToolUserChecksAtStart$'
	[driver-cost-grows-with-history]='^TestStepOverheadDeep(Run|Split)$'
	[driver-runs-bundle-hook-twice]='^TestFreshChildKeepsBundleHooks$'
	[driver-reads-whole-log]='^(TestDriverMemoryA10|TestStepOverheadDeep(Run|Split))$'
	[drop-live-tool-input]='^TestToolInputStreamsLive$/^complete$'
	[drop-definition-turn-deadline]='^TestTurnSecondsLimit$/^running_tool$'
	[executor-cost-grows-with-history]='^TestStepOverheadDeep(Run|Split)$'
	[executor-ignores-lost-records]='^TestAnExecutorThatIsGoneEndsItsCalls$/^records_removed_while_running$'
	[fail-when-no-compaction-fits]='^TestAcceptedInputsStaySendable$/^(run|split)$/^no_compaction_fits_the_first_route$'
	[fork-drops-inherited-hooks]='^TestSubagentForkKeepsInheritedHooks$'
	[fork-restores-rewind-target-definition]='^TestForkHistoricalDefinitionAuthority$'
	[fork-uses-latest-definition]='^TestForkHistoricalDefinitionAuthority$'
	[ignore-anthropic-many-image-limit]='^TestAcceptedInputsStaySendable$/^(run|split)$/^Anthropic_many-image_history$'
	[ignore-definition-model-calls]='^TestDefinitionModelCalls$'
	[ignore-definition-output-tokens]='^TestDefinitionOutputTokens$/^definition$'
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
	[loader-reads-and-discards-older]='^TestDriverMemoryCheckpointHistory(Run|Split)$'
	[measure-tail-by-index]='^TestMeteredSizeCountsInputCommittedDuringTheCall$'
	[shallow-step-prefix]='^TestStepOverheadLong999Run$'
	[stop-at-ineffective-shake]='^TestAcceptedInputsStaySendable$/^(run|split)$/^shake_leaves_the_request_too_large$'
	[treat-all-images-as-wide]='^TestAcceptedInputsStaySendable$/^(run|split)$/^Anthropic_small_images_past_twenty$'
	[unbound-summary-transcript]='^TestAcceptedInputsStaySendable$/^(run|split)$/^summary_bounds_the_covered_transcript$'
)
witness() {
	local test=$1
	shift
	for message; do
		printf '%s\t%s\n' "$test" "$message"
	done
}

both_layouts() {
	local test=$1 layout
	shift
	for layout in run split; do
		witness "${test//%/$layout}" "$@"
	done
}

sendable() {
	local test=$1
	shift
	both_layouts "TestAcceptedInputsStaySendable/%/$test" "$@"
}

sendable_with_rig_evidence() {
	local layout
	for layout in run split; do
		local rig="TestAcceptedInputsStaySendable/$layout"
		printf '%s\t%s\t%s\t%s\n' "$rig/$1" "$2" "$3" "$rig"
	done
}

witnesses() {
	local layout test size
	case "$1" in
		accept-ineffective-shake)
			witness TestAShakeThatLeavesTheRequestTooLargeFallsThrough 'want soft, after a shake that left the request too large' ;;
		accept-unshrinking-shake)
			witness TestAnAutomaticCompactionShrinksTheRequestOrWritesNothing 'less than its minimum' ;;
		accept-oversized-prompt)
			sendable unshrinkable_text 'want prompt_too_large' 'refused prompt committed' 'Code:context_overflow' ;;
		authenticate-first-caller|log-permits-every-actor)
			both_layouts TestActorsAcceptance/% "the peer must not read the owner's session" ;;
		driver-ignores-gone-executors)
			for test in restarted_without_records replaced_by_a_new_id; do
				witness "TestAnExecutorThatIsGoneEndsItsCalls/$test" 'the call never ended'
			done ;;
		driver-ignores-record)
			both_layouts TestExecutorReconcile/%/a_running_tool_is_attached "want the tool's own result" ;;
		driver-keeps-history)
			for layout in Run Split; do
				witness "TestDriverMemoryTurns$layout" 'an idle session must cost it nothing'
			done ;;
		driver-loads-whole-history)
			for layout in Run Split; do
				test="TestDriverMemoryCheckpointHistory$layout"
				witness "$test/memory/200MiB" "a held turn's memory must not grow with the history behind its checkpoint"
				witness "$test/resume_bytes/200MiB" '200MiB: resume must read only from the newest checkpoint' \
					'resume read an event from before the newest checkpoint'
			done ;;
		driver-cost-grows-with-history|driver-reads-whole-log|executor-cost-grows-with-history)
			case "$1" in
				driver-cost-grows-with-history) local diagnostic='a step must cost no more as the history grows' ;;
				driver-reads-whole-log)
					both_layouts TestDriverMemoryA10/% 'the bytes a resume reads must not grow with the history'
					local diagnostic='a step must read no more as the history grows' ;;
				executor-cost-grows-with-history) local diagnostic="a step's executor cost must not grow with the history" ;;
			esac
			for layout in Run Split; do
				witness "TestStepOverheadDeep$layout" "$diagnostic"
			done ;;
		executor-ignores-lost-records)
			witness TestAnExecutorThatIsGoneEndsItsCalls/records_removed_while_running 'the executor kept running without its records' ;;
		fail-when-no-compaction-fits)
			sendable no_compaction_fits_the_first_route 'prompt 2 ended context_overflow' 'found 1 checkpoints, want the opening and a compacted window' ;;
		ignore-anthropic-many-image-limit)
			sendable Anthropic_many-image_history 'image 21 ended' 'Code:provider_error'
			sendable_with_rig_evidence Anthropic_many-image_history 'image 21 ended' 'an image exceeds 3000 pixels in a many-image request' ;;
		ignore-fallback-image-tokens)
			sendable fallback_uses_its_own_image_token_cost 'provider rejected an oversized request on image-window' ;;
		ignore-provider-image-budgets)
			sendable provider_image_count_across_turns 'third request had 101 images'
			for layout in run split; do
				printf '%s\t%s\t%s\n' "TestAcceptedInputsStaySendable/$layout/provider_request_bytes_across_turns" \
					'large image 4 ended provider_error' 'provider request byte limit exceeded'
			done ;;
		ignore-route-image-limits)
			sendable plain 'model received 2 images, want 0' 'Code:provider_error'
			sendable limited 'model received 2 images, want 1' 'Code:provider_error' ;;
		ignore-summary-output-tokens)
			sendable summary_leaves_room_for_output 'provider rejected an oversized request on small-window' ;;
		ignore-summary-size)
			sendable summary_fits_the_larger_fallback 'provider rejected an oversized request on small-window' ;;
		ignore-tool-tokens)
			sendable tools_count_toward_the_model_window 'provider rejected an oversized request on tool-narrow'
			sendable tools_count_toward_compaction 'provider rejected an oversized request on tool-compaction' ;;
		loader-reads-and-discards-older)
			for layout in Run Split; do
				for size in 20 50 200; do
					witness "TestDriverMemoryCheckpointHistory$layout/resume_bytes/${size}MiB" 'resume read an event from before the newest checkpoint'
				done
			done ;;
		measure-tail-by-index)
			witness TestMeteredSizeCountsInputCommittedDuringTheCall 'the metering-gap request went to "small", want big' ;;
		shallow-step-prefix)
			witness TestStepOverheadLong999Run 'step window resumed at the wrong depth' ;;
		stop-at-ineffective-shake)
			sendable shake_leaves_the_request_too_large 'prompt 2 ended context_overflow' 'no soft checkpoint kept the session sendable' ;;
		treat-all-images-as-wide)
			sendable Anthropic_small_images_past_twenty 'the 21st small-image request carried 20 images' ;;
		unbound-summary-transcript)
			sendable_with_rig_evidence summary_bounds_the_covered_transcript 'prompt 2 ended context_overflow' 'no model wrote the summary: context_overflow' ;;
		driver-drops-bundle-hooks)
			both_layouts TestFreshChildKeepsBundleHooks/% 'bundle-worker bypassed the bundle guard' 'bundle-nested bypassed the bundle guard' ;;
		driver-runs-bundle-hook-twice)
			both_layouts TestFreshChildKeepsBundleHooks/% 'write to guarded/bundle-selected.txt recorded 2 PreToolUse facts' ;;
		fork-drops-inherited-hooks)
			both_layouts TestSubagentForkKeepsInheritedHooks/% 'forked child bypassed inherited guard' ;;
		fork-restores-rewind-target-definition)
			both_layouts TestForkHistoricalDefinitionAuthority/% "root fork restored the rewind target's definition" "task-child fork restored the rewind target's definition" ;;
		fork-uses-latest-definition)
			both_layouts TestForkHistoricalDefinitionAuthority/% 'historical fork used the latest definition' ;;
		bash-interceptor-allows-denials)
			both_layouts TestBashInterceptorInSession/% 'the model received the contents of the refused read' 'sed target holds "b\n"' ;;
		bash-interceptor-checks-piped-stdin)
			both_layouts TestBashInterceptorInSession/% 'pipeline did not run (hook=deny' ;;
		child-mcp-ignores-subset)
			both_layouts TestChildMCPNarrowing/% 'a child without parent authority was created' ;;
		child-mcp-offers-unnarrowed-tools)
			both_layouts TestChildMCPNarrowing/% 'child MCP tools:' ;;
		driver-drops-inherited-hooks)
			both_layouts TestChildKeepsParentHooks/% 'guarded/x.txt exists' ;;
		driver-ignores-hook-deny)
			both_layouts TestHookBlocks/%/deny-path 'guarded/x.txt exists' ;;
		driver-ignores-mcp-ends-turn-wildcard)
			witness TestMCPDefinitionEndsTurn/mcp-stdio 'did not end the turn after its result' ;;
		driver-loads-workspace-hooks)
			both_layouts TestHookSources/% 'workspace bash call refused' ;;
		driver-repeats-stop-hook)
			both_layouts TestStopContinuesOnce/% 'Stop hook repeated' ;;
		driver-reruns-hook)
			both_layouts TestHookFactBeforeAct/% 'the hook ran twice' ;;
		driver-resends-mcp-driver|driver-resends-mcp-executor)
			local side="${1##*-}"
			for layout in run split; do
				test="TestMCPCallMayHaveRun/${side}_side/$layout"
				witness "$test" "the server got 2 requests for one call ($test)"
			done ;;
		driver-sends-http-mcp-to-executor)
			witness TestMCPPlacement 'executor received the driver'\''s HTTP server' ;;
		driver-tool-user-skips-start-check)
			witness TestDriverToolUserChecksAtStart/flag_overrides_config 'opened the log before the tool-user check' ;;
		drop-live-tool-input)
			witness TestToolInputStreamsLive/complete 'two successive live ACP draft snapshots before the provider completes' ;;
		drop-definition-turn-deadline)
			witness TestTurnSecondsLimit/running_tool 'want cost_limit/turn_seconds' ;;
		ignore-definition-model-calls)
			witness TestDefinitionModelCalls 'definition limit sent 3 provider requests' ;;
		ignore-definition-output-tokens)
			witness TestDefinitionOutputTokens/definition 'provider max_tokens = 48, want 23' ;;
		executor-ignores-workspace)
			both_layouts TestHookWorkspaceBinding/% 'the mismatched workspace let the tool run' ;;
		gateway-ignores-forged-hooks)
			both_layouts TestHookInputCannotForgeInheritance/% \
				'client-sent inherited_hooks was not refused by session/prompt' \
				'client-sent inherited_hooks was not refused by _session/steering' \
				'client-sent inherited_hooks was not refused by _dev.theorem.legion/submit' ;;
		gateway-ignores-workspace)
			both_layouts TestHookWorkspaceBinding/% 'session/new accepted the wrong workspace' \
				'workspace method accepted the wrong workspace' 'workspace request appended 1 workspace_set events' ;;
		mcp-refreshes-tools-mid-window)
			both_layouts TestMCPToolListAtWindowBoundary/% 'the tool list changed inside the same window' ;;
		mcp-result-skips-chunking)
			both_layouts TestMCPLargeResult/% 'model-visible bytes' ;;
		request-prepends-hook-text)
			both_layouts TestHookAddsText/% 'hook text broke the model request prefix' ;;
		window-keeps-old-authority)
			both_layouts TestDefinitionReloadPublishesItsOwnAuthority/% 'replacement window used stale hook authority' ;;
		window-switches-while-busy)
			both_layouts TestDefinitionReloadPublishesItsOwnAuthority/% 'busy checkpoint switched deployment authority' ;;
		window-replays-old-hooks)
			both_layouts TestDefinitionReloadRecoveryKeepsHookHistory/% 'recovery replayed a settled hook' ;;
		recovered-setup-omits-definition)
			both_layouts TestDefinitionRecordedAfterSetupRecovers/% 'recovered setup called the model without recording its definition' ;;
		opening-checkpoint-consumes-compaction)
			both_layouts TestDefinitionRecoveryPreservesRequestedCompaction/% 'opening checkpoint made recovery skip the requested compaction' ;;
		failed-setup-starts-mcp)
			both_layouts TestDefinitionRecordedAfterSetupRecovers/% 'failed setup started an MCP server' ;;
		replay-drops-skipped-compaction)
			both_layouts TestReplayAnswersSkippedInitialCompaction/%/no_prompt 'replay did not settle a skipped compaction'
			both_layouts TestReplayAnswersSkippedInitialCompaction/%/compact_first 'replay did not settle a skipped compaction' ;;
		recovery-skips-invalidated-compaction)
			both_layouts TestRecoveryRetriesCompactionWithUnansweredInput/% 'recovery skipped an invalidated compaction' ;;
		pinned-setup-hides-mcp)
			both_layouts TestPinnedDefinitionKeepsMCPToolsAfterSetupRecovers/% 'recovered pinned setup hid its MCP tool' ;;
		unreadable-definition-offers-bundle-mcp)
			both_layouts TestUnreadableDefinitionDoesNotOfferBundleMCP/% 'unreadable definition offered deployment MCP' ;;
		*) return 1 ;;
	esac
}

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
	wanted=$(witnesses "$control")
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
	test_dir=$here
	test_args=(.)
	harness=$work/legion-harness
	toolwrap=$work/legion-toolwrap
	if [ "$control" = measure-tail-by-index ] || [ "$control" = accept-ineffective-shake ] || [ "$control" = accept-unshrinking-shake ]; then
		test_dir=$daemon
		test_args=(-overlay "$work/overlay.json" ./internal/agentsession/driver)
	elif [ "$control" = driver-tool-user-skips-start-check ]; then
		test_dir=$daemon
		test_args=(-overlay "$work/overlay.json" ./cmd/legion-harness)
	elif [ "$control" = shallow-step-prefix ]; then
		harness=${LEGION_HARNESS_E2E_HARNESS:-}
		toolwrap=${LEGION_HARNESS_E2E_TOOLWRAP:-}
	else
		if ! (cd "$daemon" && go build -overlay "$work/overlay.json" -o "$harness" ./cmd/legion-harness &&
			go build -overlay "$work/overlay.json" -o "$toolwrap" ./cmd/legion-toolwrap) >"$work/build.log" 2>&1; then
			echo "control $control: the mutant does not build ($work/build.log)"
			failed=1
			continue
		fi
	fi
	case "$control" in
		driver-loads-whole-history|loader-reads-and-discards-older|shallow-step-prefix) test_args=(-overlay "$work/overlay.json" .) ;;
	esac
	if LEGION_HARNESS_E2E_HARNESS=$harness LEGION_HARNESS_E2E_TOOLWRAP=$toolwrap \
		bash "$root/bazel/control_run.sh" "$control" '' "$wanted" \
			go -C "$test_dir" test -v -count=1 -timeout 120m -run "$run" "${test_args[@]}" -args \
			>"$work/test.log" 2>&1; then
		echo "control $control: $run failed against the mutant, as it must ($work/test.log)"
	else
		echo "control $control: FAILED: $run did not prove the planted fault ($work/test.log)"
		failed=1
	fi
	grep -F -- "control $control:" "$work/test.log"
done
exit "$failed"
