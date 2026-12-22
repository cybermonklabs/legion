#!/usr/bin/env bash
# forced-run.sh [--inverted] [--no-guard] [--timeout <d>] <module dir> <package> <TestName> '<recorded assertion text>' <overlay.json>
#
# One run of one Go test under a forcing's overlay, read into a verdict. Run it from a tree's root
# (the repository root): <module dir> and <overlay.json> are paths relative to it, and the overlay
# is forced/<id>.json as make-overlay.sh writes it, so one command line reads each tree's own
# overlay. <id> is the overlay's file name without .json. In <module dir> it runs
#
#   go test -count=1 -v $FORCED_RUN_GOFLAGS [-timeout <d>] -overlay=<overlay.json, absolute> -run '^<TestName>$' ./<package>/
#
# (FORCED_RUN_GOFLAGS, word-split, holds extra flags such as -p=1), streams go's output, and ends
# with the line "forced-run: exit <n>: <reason>". Its own lines all start with "forced-run: ", and
# those lines are never read as go's output.
# --timeout <d> passes -timeout <d> to go test (a Go duration: 90s, 2m, 0 for none), so a run that
# waits for its give-up ends within it, in a panic that reads 2. It comes after FORCED_RUN_GOFLAGS,
# so it wins over a -timeout there.
#
# Exit 0: a top-level line "--- PASS: <TestName> (", the package's "ok" line and no package FAIL
#         line, and the guard holds.
# Exit 1: a top-level line "--- FAIL: <TestName> (" (a parent's over its failing subtests counts),
#         the output holds the recorded text verbatim, and the guard holds.
# Exit 2: every other end: a missing overlay file (checked before go runs), a build failure, no
#         test matched, a skip, any line starting "panic:" (a panic or "test timed out") or
#         "fatal error:", a fail without the recorded text, no result line or more than one, a
#         pass the package run then failed, or the guard failing.
# The guard: exactly one line "FORCED <id>", alone (fmt.Println) or after ": " (t.Log's
# "    x_test.go:12: FORCED <id>"), which says the forcing ran, once. Zero lines or two and more
# read 2. --no-guard skips it, for a planted base whose forcing is empty.
# --inverted swaps 0 and 1, for a vacuous arm's planted defect; 2 stays 2.
#
# FORCED_RUN_READ=<file>: run no go; read <file> as the run's output (a fixture, or the recorded
# output of an earlier run, whose "forced-run: " lines are skipped). The overlay is then only named,
# for its <id>, and need not exist. The live run reads its output through the same function.
set -uo pipefail

usage='usage: forced-run.sh [--inverted] [--no-guard] [--timeout <d>] <module dir> <package> <TestName> '\''<recorded assertion text>'\'' <overlay.json>'
out=''

verdict() {
	printf 'forced-run: exit %s: %s\n' "$1" "$2"
	exit "$1"
}

# shellcheck disable=SC2317 # run by the EXIT trap
cleanup() { if [ -n "$out" ]; then rm -f -- "$out"; fi; }
trap cleanup EXIT
trap 'verdict 2 "interrupted"' HUP INT TERM

# decide <output file> <TestName> <recorded text> <id> <guard 1|0>: prints "<code><tab><reason>".
decide() {
	FR_NAME=$2 FR_TEXT=$3 FR_ID=$4 FR_GUARD=$5 awk '
		function verdict(code, reason) { print code "\t" reason; exit }
		BEGIN {
			name = ENVIRON["FR_NAME"]; text = ENVIRON["FR_TEXT"]; id = ENVIRON["FR_ID"]
			guard = ENVIRON["FR_GUARD"] == "1"
			pass = "--- PASS: " name " ("; fail = "--- FAIL: " name " ("; skip = "--- SKIP: " name " ("
			forced = "FORCED " id; afterColon = ": " forced
		}
		index($0, "forced-run: ") == 1 { next }
		{ lines++ }
		index($0, pass) == 1 { passes++ }
		index($0, fail) == 1 { fails++ }
		index($0, skip) == 1 { skips++ }
		index($0, "panic:") == 1 && panicLine == "" { panicLine = $0 }
		index($0, "fatal error:") == 1 && fatalLine == "" { fatalLine = $0 }
		index($0, "[build failed]") || index($0, "[setup failed]") { buildFailed++ }
		index($0, "no tests to run") { noTests++ }
		/^ok[ \t]/ { okLines++ }
		$0 == "FAIL" || index($0, "FAIL\t") == 1 { packageFails++ }
		index($0, text) { holdsText++ }
		$0 == forced || (length($0) > length(afterColon) && substr($0, length($0) - length(afterColon) + 1) == afterColon) { forcedLines++ }
		END {
			if (!lines) verdict(2, "the run printed nothing")
			if (buildFailed) verdict(2, "the build failed")
			if (panicLine != "") verdict(2, "the run panicked: " panicLine)
			if (fatalLine != "") verdict(2, "the run died: " fatalLine)
			if (noTests) verdict(2, "no tests to run: no test matched ^" name "$")
			if (skips) verdict(2, name " skipped (--- SKIP)")
			if (passes + fails == 0) verdict(2, "no result line --- PASS or --- FAIL of " name)
			if (passes + fails > 1) verdict(2, passes " --- PASS and " fails " --- FAIL lines of " name ", want one")
			if (guard && forcedLines != 1) verdict(2, "the guard: " forcedLines + 0 " lines FORCED " id ", want exactly 1")
			held = guard ? ", FORCED " id " once" : ", the guard skipped (--no-guard)"
			if (passes) {
				if (packageFails) verdict(2, name " passed, but the package run then failed (a FAIL line)")
				if (!okLines) verdict(2, name " passed, but the package run printed no ok line")
				verdict(0, "--- PASS: " name held)
			}
			if (!holdsText) verdict(2, "--- FAIL: " name ", but the output does not hold the recorded text: " text)
			verdict(1, "--- FAIL: " name " at the recorded text" held)
		}
	' "$1"
}

inverted=0
guard=1
timeout=''
while [ "$#" -gt 0 ]; do
	case "$1" in
	--inverted) inverted=1 ;;
	--no-guard) guard=0 ;;
	--timeout)
		[ "$#" -ge 2 ] || verdict 2 "--timeout needs a duration; $usage"
		[[ $2 =~ ^[0-9][0-9a-zµ.]*$ ]] || verdict 2 "bad --timeout '$2': want a Go duration such as 90s or 2m"
		timeout=$2
		shift
		;;
	--) shift && break ;;
	-*) verdict 2 "unknown option $1; $usage" ;;
	*) break ;;
	esac
	shift
done
[ "$#" -eq 5 ] || verdict 2 "$usage"
module=$1
package=$2
name=$3
text=$4
overlay=$5

[[ $name =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || verdict 2 "bad TestName '$name': want one top-level test's name"
[ -n "$text" ] || verdict 2 "the recorded assertion text is empty"
[[ $text == *$'\n'* ]] && verdict 2 "the recorded assertion text holds a newline: give one line"
case "$overlay" in
*.json) ;;
*) verdict 2 "the overlay '$overlay' is not a .json file" ;;
esac
id=$(basename -- "$overlay" .json)
[ -n "$id" ] || verdict 2 "the overlay '$overlay' names no id"
package=${package#./}
package=${package%/}
case "$package" in
'' | .) target=./ ;;
/* | .. | ../* | */.. | */../*) verdict 2 "bad package '$2': want a path inside the module" ;;
*) target=./$package/ ;;
esac

if [ -n "${FORCED_RUN_READ:-}" ]; then
	[ -f "$FORCED_RUN_READ" ] || verdict 2 "FORCED_RUN_READ names no file: $FORCED_RUN_READ"
	printf 'forced-run: read %s (no go run)\n' "$FORCED_RUN_READ"
	result=$(decide "$FORCED_RUN_READ" "$name" "$text" "$id" "$guard") || verdict 2 "cannot read $FORCED_RUN_READ"
else
	[ -f "$overlay" ] || verdict 2 "the overlay file is missing: $overlay (from $PWD)"
	[ -d "$module" ] || verdict 2 "the module dir is missing: $module (from $PWD)"
	overlay_abs=$(cd -- "$(dirname -- "$overlay")" && pwd)/$(basename -- "$overlay") || verdict 2 "cannot enter the overlay's directory"
	out=$(mktemp "${TMPDIR:-/tmp}/forced-run.XXXXXX") || verdict 2 "cannot make a temporary file"
	read -r -a extra <<<"${FORCED_RUN_GOFLAGS:-}"
	cmd=(go test -count=1 -v "${extra[@]}")
	[ -n "$timeout" ] && cmd+=(-timeout "$timeout")
	cmd+=("-overlay=$overlay_abs" -run "^$name\$" "$target")
	printf 'forced-run: run in %s: %s\n' "$module" "${cmd[*]@Q}"
	(cd -- "$module" && exec "${cmd[@]}") 2>&1 | tee -- "$out"
	go_status=${PIPESTATUS[0]}
	printf 'forced-run: go test exited %s\n' "$go_status"
	result=$(decide "$out" "$name" "$text" "$id" "$guard") || verdict 2 "cannot read the run's output"
fi

code=${result%%$'\t'*}
reason=${result#*$'\t'}
case "$code" in
0 | 1 | 2) ;;
*) verdict 2 "the output reader answered '$result'" ;;
esac
if [ "$inverted" = 1 ] && [ "$code" != 2 ]; then
	code=$((1 - code))
	reason="inverted: $reason"
fi
verdict "$code" "$reason"
