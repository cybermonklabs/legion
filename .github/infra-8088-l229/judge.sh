#!/usr/bin/env bash
# judge.sh <out> [<strategy>]: the bars of the INFRA-8088 line 229 control over
# <out>/rounds/{base,head}-{1,2,3}, each round's BEP strategy held to <strategy>
# (processwrapper-sandbox by default; linux-sandbox for the GitHub-hosted side). Each round holds
# test.log, bep.json and start_ms (epoch ms at the round's start, for the date of svcinit's
# time-of-day log lines, which the run holds to UTC), and a head round its outputs'
# planted-last-tick. Exit 0 only where every bar holds in every round; 1 where one fails.
# Each head round also gets a lead record in <out>/lead.txt (all in ms; README.md names each instant).
set -u
OUT=${1:?usage: judge.sh <out> [<strategy>]}
STRATEGY=${2:-processwrapper-sandbox}
LABEL=//packages/envoy/internal/cipher/secrets:secrets_test
PLANTED_LINE=69
failures=0
bar() { # round, holds (0/1), text
	if [ "$2" = 1 ]; then
		printf '%-8s HOLDS  %s\n' "$1" "$3"
	else
		printf '%-8s FAILS  %s\n' "$1" "$3"
		failures=$((failures + 1))
	fi
}
has() { grep -qaE -- "$1" "$log"; }
field() { # line, name: the value of name=<value> or name="<value>" in line
	local rest=${1#* "$2"=}
	[ "$rest" != "$1" ] || return 1
	if [ "${rest:0:1}" = '"' ]; then
		rest=${rest:1}
		printf '%s' "${rest%%\"*}"
	else
		printf '%s' "${rest%% *}"
	fi
}
epoch_of_log_time() { # HH:MM:SS.uuuuuu, round start ms -> epoch ms (UTC), the first at or after the round's day start
	local day ms
	day=$(date -u -d "@$(($2 / 1000))" +%F)
	ms=$(($(date -u -d "$day ${1%.*}" +%s) * 1000 + 10#${1#*.} / 1000))
	[ "$ms" -ge $(($2 - 3600000)) ] || ms=$((ms + 86400000))
	printf '%s' "$ms"
}

printf 'round    status   strategy                anchor(pid comm start_ticks)       setup_ticks  anchor_start_ms  stamp_ms        svcinit_TT wrapper_TT test.timeout margin  inner_end_ms    stamp-end_ms end-(anchor+TT)_ms\n'
records=()
leads=()
for side in base head; do
	for round in 1 2 3; do
		name=$side-$round
		dir=$OUT/rounds/$name
		log=$dir/test.log
		bep=$dir/bep.json
		if [ ! -s "$log" ] || [ ! -s "$bep" ] || [ ! -s "$dir/start_ms" ]; then
			bar "$name" 0 "the round kept test.log, bep.json and start_ms"
			continue
		fi
		start_ms=$(<"$dir/start_ms")
		status=$(jq -r --arg l "$LABEL" 'select(.id.testResult.label == $l) | .testResult.status' "$bep" | tail -1)
		strategy=$(jq -r --arg l "$LABEL" 'select(.id.testResult.label == $l) | .testResult.executionInfo.strategy // ""' "$bep" | tail -1)
		header=$(grep -a -m1 'planted: now_ms=' "$log" | sed 's/^.*planted: /planted: /')
		mapfile -t ancestors < <(grep -a 'planted: ancestor ' "$log" | sed 's/^.*planted: /planted: /')
		now_ms=$(field "$header" now_ms) uptime=$(field "$header" uptime)
		test_timeout=$(field "$header" test.timeout) margin=$(field "$header" testwait.Margin)
		setup=-1 anchor=-1 svcinit=-1
		for i in "${!ancestors[@]}"; do
			line=${ancestors[$i]}
			arg1=$(field "$line" arg1) comm=$(field "$line" comm) arg0=$(field "$line" arg0)
			if [ "$setup" -lt 0 ] && [[ $arg1 == *tools/test/test-setup.sh ]]; then setup=$i anchor=$((i + 1)); fi
			if [ "$svcinit" -lt 0 ] && [[ $comm == *svcinit* || $arg0 == *svcinit* ]]; then svcinit=$i; fi
		done
		anchor_pid=- anchor_comm=- anchor_ticks=- setup_ticks=- anchor_start=- bazel_timeout=- stamp=- svcinit_tt=- wrapper_tt=-
		if [ -n "$header" ] && [ "${#ancestors[@]}" -gt 0 ]; then
			wrapper_tt=$(field "${ancestors[0]}" TEST_TIMEOUT)
			stamp=$(field "${ancestors[0]}" LEGION_ACTION_DEADLINE_MS)
		fi
		if [ "$setup" -ge 0 ] && [ "$anchor" -lt "${#ancestors[@]}" ]; then
			setup_ticks=$(field "${ancestors[$setup]}" start_ticks)
			anchor_pid=$(field "${ancestors[$anchor]}" pid)
			anchor_comm=$(field "${ancestors[$anchor]}" comm)
			anchor_ticks=$(field "${ancestors[$anchor]}" start_ticks)
			bazel_timeout=$(field "${ancestors[$setup]}" TEST_TIMEOUT)
			anchor_start=$((now_ms - (10#${uptime/./} - anchor_ticks) * 10))
		fi
		[ "$svcinit" -ge 1 ] && svcinit_tt=$(field "${ancestors[$((svcinit - 1))]}" TEST_TIMEOUT)
		duration_line=$(grep -a -m1 -E '^[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{6} Test duration: ' "$log")
		inner_end=- stamp_to_end=- end_past_deadline=-
		if [ -n "$duration_line" ]; then
			inner_end=$(epoch_of_log_time "${duration_line%% *}" "$start_ms")
			[[ $stamp =~ ^[0-9]+$ ]] && stamp_to_end=$((stamp - inner_end))
			[[ $anchor_start =~ ^[0-9]+$ && $bazel_timeout =~ ^[0-9]+$ ]] && end_past_deadline=$((inner_end - anchor_start - bazel_timeout * 1000))
		fi
		records+=("$(printf '%-8s %-8s %-23s %-34s %-12s %-16s %-15s %-10s %-10s %-12s %-7s %-15s %-12s %s' \
			"$name" "${status:-none}" "${strategy:-none}" "$anchor_pid $anchor_comm $anchor_ticks" "$setup_ticks" "$anchor_start" "$stamp" \
			"$svcinit_tt" "$wrapper_tt" "${test_timeout:--}" "${margin:--}" "$inner_end" "$stamp_to_end" "$end_past_deadline")")
		printf '%s\n' "${records[-1]}"

		bar "$name" "$([ "$strategy" = "$STRATEGY" ] && echo 1 || echo 0)" "BEP executionInfo.strategy is $STRATEGY (got '${strategy:-none}')"
		bar "$name" "$([ -n "$header" ] && [ "$setup" -ge 0 ] && [[ $anchor_ticks =~ ^[0-9]+$ ]] && echo 1 || echo 0)" "the planted test recorded its ancestors up to test-setup.sh's parent"
		if [ "$side" = base ]; then
			bar "$name" "$([ "$status" = TIMEOUT ] && echo 1 || echo 0)" "the label ends TIMEOUT (got '${status:-none}')"
			bar "$name" "$(has '-- Test timed out at' && echo 1 || echo 0)" "test.log shows '-- Test timed out at'"
			bar "$name" "$(has 'Shutdown requested' && echo 1 || echo 0)" "test.log shows svcinit's 'Shutdown requested'"
			bar "$name" "$(has 'panic: test timed out' && echo 0 || echo 1)" "test.log shows no 'panic: test timed out'"
		else
			bar "$name" "$(has 'panic: test timed out after' && echo 1 || echo 0)" "test.log shows 'panic: test timed out after'"
			bar "$name" "$(awk '/running tests:/ {r = NR} r && NR > r && NR <= r + 5 && /TestPlantedHang/ {found = 1} END {exit !found}' "$log" && echo 1 || echo 0)" "'running tests:' names TestPlantedHang"
			bar "$name" "$(has "planted_hang_test\\.go:$PLANTED_LINE( |\$)" && has '\[chan receive' && echo 1 || echo 0)" "the dump holds the planted goroutine at planted_hang_test.go:$PLANTED_LINE [chan receive]"
			bar "$name" "$(has '-- Test timed out at' && echo 0 || echo 1)" "test.log shows no '-- Test timed out at'"
			bar "$name" "$(has 'Shutdown requested' && echo 0 || echo 1)" "test.log shows no 'Shutdown requested'"
			bar "$name" "$([ "$status" = FAILED ] && echo 1 || echo 0)" "the label ends FAILED, not TIMEOUT (got '${status:-none}')"
			bar "$name" "$([[ $end_past_deadline =~ ^-?[0-9]+$ ]] && [ "$end_past_deadline" -le 0 ] && echo 1 || echo 0)" "svcinit's 'Test duration' (the inner's end) is no later than the anchor's start + TEST_TIMEOUT (end - deadline: $end_past_deadline ms)"
			bar "$name" "$(has 'case cap: .*unfinished Go cases: .*TestPlantedHang' && echo 1 || echo 0)" "test.log shows the case cap's 'unfinished Go cases: TestPlantedHang' line"
			tick_file=$dir/outputs/planted-last-tick
			[ -s "$tick_file" ] || tick_file=$dir/outputs/unzipped/planted-last-tick
			tick=$(tr -d ' \n' <"$tick_file" 2>/dev/null)
			bar "$name" "$([[ $tick =~ ^[0-9]{13}$ ]] && echo 1 || echo 0)" "the outputs hold planted-last-tick (got '${tick:-none}')"
			deadline=$(field "$header" t.Deadline_ms) deadline=${deadline%%,*}
			deadline_to_stamp=- tick_to_stamp=- end_after_tick=- lead=-
			if [[ $stamp =~ ^[0-9]+$ ]]; then
				[[ $deadline =~ ^[0-9]+$ ]] && deadline_to_stamp=$((deadline - stamp))
				[[ $tick =~ ^[0-9]+$ ]] && tick_to_stamp=$((tick - stamp))
			fi
			[[ $tick =~ ^[0-9]+$ && $inner_end =~ ^[0-9]+$ ]] && end_after_tick=$((inner_end - tick))
			[[ $end_past_deadline =~ ^-?[0-9]+$ ]] && lead=$((-end_past_deadline))
			leads+=("$(printf '%-8s t.Deadline-stamp_ms=%s last_tick-stamp_ms=%s inner_end-last_tick_ms=%s (anchor+TT)-inner_end_ms=%s' \
				"$name" "$deadline_to_stamp" "$tick_to_stamp" "$end_after_tick" "$lead")")
			printf 'lead     %s\n' "${leads[-1]}"
		fi
	done
done
printf '%s\n' "${records[@]}" >"$OUT/records.txt"
printf '%s\n' "${leads[@]}" >"$OUT/lead.txt"
if [ "$failures" -eq 0 ]; then
	echo "judge: every bar holds in all 6 rounds"
	exit 0
fi
echo "judge: $failures bar(s) fail"
exit 1
