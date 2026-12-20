#!/usr/bin/env bash
# bazel-job.sh [--dry-run] [--keep-job]: round 4's Bazel Job at the final head, through the runner:
# lib.sh and bazel-command.sh as one command. The labels are round 3's five, each of which the final
# head's BUILD.bazel must still declare, and each part of listener_test that runs a group of
# test_groups.bzl listener_test skips, read from that BUILD.bazel, so no test of those five falls out.
set -u
. "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/common.sh"
options "$@"
F=$(commit_param final_head) || exit 64
rows_file=$(param row_tests "$jobs_here/row-tests.txt") || exit 64
rows=$(test_names "$rows_file") || exit 64
[ -n "$rows" ] || refuse "$rows_file names no test"
gv_file=$(param gvisor_skips /legion/scratch/tmp/i8446/r4ctl/i8446-controls/gvisor-skips.txt) || exit 64
gv=$(test_names "$gv_file") || exit 64
row274=TestTheListenerOpensV1AndPicksUpTheBucketItMayNotOpenYet
# shellcheck disable=SC2086 # one test name a line
defined "$F" packages/envoy/cmd/listener $rows $row274

labels=(
	//packages/envoy/cmd/listener:listener_group1_test
	//packages/envoy/cmd/listener:listener_test
	//packages/envoy/internal/bus:bus_test
	//packages/envoy/internal/dispatch/outbox:outbox_test
	//packages/envoy/internal/dispatch/outbox:outbox_alone_test
)
missing=''
for label in "${labels[@]}"; do
	pkg=${label#//}
	git -C "$REPO" show "$F:${pkg%%:*}/BUILD.bazel" | grep -q "^    name = \"${label##*:}\"," || missing+=" $label"
done
[ -z "$missing" ] || refuse "the BUILD.bazel files at ${F:0:12} declare none of:$missing (renamed or removed: name the new labels in this wrapper)"

build=$(git -C "$REPO" show "$F:packages/envoy/cmd/listener/BUILD.bazel") || refuse "cannot read cmd/listener/BUILD.bazel at $F"
skipped=$(awk '/^go_test\(/ { inb = 1; buf = ""; next } inb { buf = buf "\n" $0 } inb && /^\)/ { if (buf ~ /\n    name = "listener_test",/) { print buf; exit } inb = 0 }' <<<"$build" |
	grep -oE 'GROUPS\[[0-9]+\]' | grep -oE '[0-9]+' | sort -un)
parts=$(awk '
	/^go_test_part\(/ { inb = 1; name = ""; of = ""; idx = ""; next }
	inb && /^    name = "/ { name = $3; gsub(/[",]/, "", name) }
	inb && /^    of = "/ { of = $3; gsub(/[",]/, "", of) }
	inb && /anchored\(GROUPS\[[0-9]+\]\)/ { s = $0; sub(/.*anchored\(GROUPS\[/, "", s); sub(/\].*/, "", s); idx = s }
	inb && /^\)/ { if (of == "listener_test" && idx != "") print idx, name; inb = 0 }
' <<<"$build")
[ -n "$skipped" ] || refuse "listener_test at ${F:0:12} skips no GROUPS entry, so its parts are unknown: read cmd/listener/BUILD.bazel and name the labels in this wrapper"
for i in $skipped; do
	part=$(awk -v i="$i" '$1 == i { print $2 }' <<<"$parts")
	[ -n "$part" ] || refuse "listener_test at ${F:0:12} skips GROUPS[$i] and no go_test_part of listener_test runs it"
	[ "$i" != 0 ] || [ "$part" = listener_group1_test ] || refuse "GROUPS[0] at ${F:0:12} runs in $part, not listener_group1_test: row 274's condition names that label"
	case " ${labels[*]} " in
	*" //packages/envoy/cmd/listener:$part "*) ;;
	*) labels+=("//packages/envoy/cmd/listener:$part") ;;
	esac
done
g=$(git -C "$REPO" show "$F:packages/envoy/cmd/listener/test_groups.bzl" |
	awk -v t="\"$row274\"" '/^GROUPS = \[/ { on = 1; next } on && /^    \[/ { n++ } on && index($0, t) { print n; exit } on && /^\]/ { exit }')
[ "$g" = 1 ] || refuse "$row274 is in group '${g:-none}' of test_groups.bzl at ${F:0:12}, not GROUPS[0], so listener_group1_test's log cannot hold its PASS line"
echo "r4jobs: labels at ${F:0:12}: ${labels[*]}"

words() { paste -sd ' ' <<<"$1"; }
text=$(command_text "$jobs_here/bazel-command.sh" FINAL_HEAD="$F" LABELS="${labels[*]}" ROW_TESTS="$(words "$rows")" GVISOR_SKIPS="$(words "$gv")") || exit 64
launch r4-bazel bazel-job "$F" "INFRA-8446 r4 Bazel Job at ${F:0:12}" "$text" \
	--mem 12Gi --work-disk 64Gi --deadline 14400
