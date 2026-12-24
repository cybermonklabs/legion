#!/usr/bin/env bash
# Applies controls/<control>.patch to private copies of its files. The end-to-end controls build
# legion-harness and legion-toolwrap with those copies (go build -overlay); the driver control
# runs its test with go test -overlay. Each control must fail with the expected test message.
#
#   packages/daemon/internal/agentsession/e2e/controls.sh [control...]
#
# With no control named it runs every patch under controls/. It needs Go and LEGION_TEST_PG_DSN,
# as the tests do, writes only under a new directory in TMPDIR, and leaves the checkout as it
# found it. Each control's work directory, with its test output, is named in what it prints.
# The whole-history control also needs jq to match each failing subtest in Go's JSON output.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
daemon=$(cd "$here/../../.." && pwd)
root=$(cd "$daemon/../.." && pwd)

# The tests each control must fail, and the messages their failure must hold, separated by |:
# the log must hold each one. Name only the tests that hold those messages: every test a
# pattern matches runs in full against the mutant, and a prefix such as ^TestDriverMemory
# matches each memory test.
declare -A runs=(
	[accept-ineffective-shake]='^TestAShakeThatLeavesTheRequestTooLargeFallsThrough$'
	[accept-unshrinking-shake]='^TestAnAutomaticCompactionShrinksTheRequestOrWritesNothing$'
	[accept-oversized-prompt]='^TestAcceptedInputsStaySendable$/^(run|split)$/^unshrinkable_text$'
	[authenticate-first-caller]='^TestActorsAcceptance$'
	[driver-ignores-gone-executors]='^TestAnExecutorThatIsGoneEndsItsCalls$/^(restarted_without_records|replaced_by_a_new_id)$'
	[driver-ignores-record]='^TestExecutorReconcile$/^(run|split)$/^a_running_tool_is_attached$'
	[driver-keeps-history]='^TestDriverMemoryTurns(Run|Split)$'
	[driver-loads-whole-history]='^TestDriverMemoryCheckpointHistory(Run|Split)$'
	[driver-reads-whole-log]='^(TestDriverMemoryA10|TestStepOverheadDeep(Run|Split))$'
	[executor-cost-grows-with-history]='^TestStepOverheadDeep(Run|Split)$'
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
	[loader-reads-and-discards-older]='^TestDriverMemoryCheckpointHistory(Run|Split)$'
	[measure-tail-by-index]='^TestMeteredSizeCountsInputCommittedDuringTheCall$'
	[shallow-step-prefix]='^TestStepOverheadLong999Run$'
	[stop-at-ineffective-shake]='^TestAcceptedInputsStaySendable$/^(run|split)$/^shake_leaves_the_request_too_large$'
	[treat-all-images-as-wide]='^TestAcceptedInputsStaySendable$/^(run|split)$/^Anthropic_small_images_past_twenty$'
	[unbound-summary-transcript]='^TestAcceptedInputsStaySendable$/^(run|split)$/^summary_bounds_the_covered_transcript$'
)
declare -A messages=(
	[accept-ineffective-shake]='want soft, after a shake that left the request too large'
	[accept-unshrinking-shake]='less than its minimum'
	[accept-oversized-prompt]='want prompt_too_large|refused prompt committed|Code:context_overflow'
	[authenticate-first-caller]="the peer must not read the owner's session"
	[driver-ignores-gone-executors]='the call never ended'
	[driver-ignores-record]="want the tool's own result"
	[driver-keeps-history]='an idle session must cost it nothing'
	[driver-loads-whole-history]="a held turn's memory must not grow with the history behind its checkpoint|200MiB: resume must read only from the newest checkpoint|resume read an event from before the newest checkpoint"
	[driver-reads-whole-log]='must not grow with the history|a step must read no more as the history grows|a step must cost no more as the history grows'
	[executor-cost-grows-with-history]="a step's executor cost must not grow with the history"
	[executor-ignores-lost-records]='the executor kept running without its records'
	[fail-when-no-compaction-fits]='prompt 2 ended context_overflow|found 1 checkpoints, want the opening and a compacted window'
	[ignore-anthropic-many-image-limit]='image 21 ended|Code:provider_error|an image exceeds 3000 pixels in a many-image request'
	[ignore-fallback-image-tokens]='provider rejected an oversized request on image-window'
	[ignore-provider-image-budgets]='third request had 101 images|large image 4 ended provider_error|provider request byte limit exceeded'
	[ignore-route-image-limits]='model received 2 images, want 0|model received 2 images, want 1|Code:provider_error'
	[ignore-summary-output-tokens]='provider rejected an oversized request on small-window'
	[ignore-summary-size]='provider rejected an oversized request on small-window'
	[ignore-tool-tokens]='provider rejected an oversized request on tool-narrow|provider rejected an oversized request on tool-compaction'
	[log-permits-every-actor]="the peer must not read the owner's session"
	[loader-reads-and-discards-older]='resume read an event from before the newest checkpoint'
	[measure-tail-by-index]='the metering-gap request went to "small", want big'
	[shallow-step-prefix]='step window resumed at the wrong depth'
	[stop-at-ineffective-shake]='prompt 2 ended context_overflow|no soft checkpoint kept the session sendable'
	[treat-all-images-as-wide]='the 21st small-image request carried 20 images'
	[unbound-summary-transcript]='prompt 2 ended context_overflow|no model wrote the summary: context_overflow'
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
	IFS='|' read -ra wanted <<<"${messages[$control]}"
	work=$(mktemp -d "${TMPDIR:-/tmp}/harness-control.XXXXXX")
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
	test_dir=$here
	test_args=(.)
	harness=$work/legion-harness
	toolwrap=$work/legion-toolwrap
	if [ "$control" = measure-tail-by-index ] || [ "$control" = accept-ineffective-shake ] || [ "$control" = accept-unshrinking-shake ]; then
		# These controls break a driver test, not an end-to-end one.
		test_dir=$daemon
		test_args=(-overlay "$work/overlay.json" ./internal/agentsession/driver)
	elif [ "$control" = shallow-step-prefix ]; then
		# Only the test binary changes. Use the normal fixture binaries.
		harness=${LEGION_HARNESS_E2E_HARNESS:-}
		toolwrap=${LEGION_HARNESS_E2E_TOOLWRAP:-}
	else
		# The mutant's legion-toolwrap, from the same overlay, is the one the tests pass to --toolwrap.
		if ! (cd "$daemon" && go build -overlay "$work/overlay.json" -o "$harness" ./cmd/legion-harness &&
			go build -overlay "$work/overlay.json" -o "$toolwrap" ./cmd/legion-toolwrap) >"$work/build.log" 2>&1; then
			echo "control $control: the mutant does not build ($work/build.log)"
			failed=1
			continue
		fi
	fi
	# These controls mutate code called by the test binary itself.
	case "$control" in
		driver-loads-whole-history|loader-reads-and-discards-older|shallow-step-prefix) test_args=(-overlay "$work/overlay.json" .) ;;
	esac
	if [ "$control" = driver-loads-whole-history ]; then
		# Require each topology's 200 MiB memory and read assertions, not any one
		# failure in the package. A crash or a timeout is not a positive control.
		status=0
		(cd "$test_dir" && LEGION_HARNESS_E2E_HARNESS=$harness \
			LEGION_HARNESS_E2E_TOOLWRAP=$toolwrap \
			go test -json -count=1 -timeout 120m -run "$run" "${test_args[@]}") >"$work/test.log" 2>&1 || status=$?
		if [ "$status" -ne 1 ] || ! jq -es --arg memory "${wanted[0]}" --arg bytes "${wanted[1]}" --arg floor "${wanted[2]}" '
			def failed($case): any(.[]; .Test == $case and .Action == "fail");
			def output($case): [.[] | select(.Test == $case and .Action == "output") | .Output] | join("");
			. as $events | all(["Run", "Split"][]; ("TestDriverMemoryCheckpointHistory" + .) as $test |
				$events | ($test + "/memory/200MiB") as $held | ($test + "/resume_bytes/200MiB") as $resume |
				failed($held) and (output($held) | contains($memory)) and
				failed($resume) and (output($resume) | contains($bytes) and contains($floor)))
		' "$work/test.log"; then
			echo "control $control: FAILED: did not catch 200 MiB held-turn and read growth in both modes ($work/test.log)"
			failed=1
			continue
		fi
		echo "control $control: caught 200 MiB held-turn and read growth in run and split ($work/test.log)"
		jq -r --arg memory "${wanted[0]}" --arg bytes "${wanted[1]}" --arg floor "${wanted[2]}" \
			'select(.Action == "output" and (.Test // "" | endswith("/200MiB")) and
				(.Output | contains($memory) or contains($bytes) or contains($floor))) | .Test + ": " + .Output' "$work/test.log"
		continue
	fi
	if (cd "$test_dir" && LEGION_HARNESS_E2E_HARNESS=$harness \
		LEGION_HARNESS_E2E_TOOLWRAP=$toolwrap go test -count=1 -timeout 120m -run "$run" "${test_args[@]}") >"$work/test.log" 2>&1; then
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
