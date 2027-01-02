#!/usr/bin/env bash
# Shows every refusal of TestSimulationStop firing, on the guest built as
# //packages/daemon/internal/agentsession/sim:stop_guest builds it (the sim package's tests with
# -tags simstop). Usage, from anywhere:
#
#   refusals.sh <checkout>/packages/daemon [log]
#
# Each case prints the binary's complete output. A case passes only if the binary fails with the
# refusal line the case names; the script exits non-zero otherwise. The omitted and duplicated
# schedule cases add one file through go's -overlay, an init that changes stopPlans, so the guest
# itself is never edited.
set -u
daemon=$(cd "$1" && pwd)
sim=$daemon/internal/agentsession/sim
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

build() { # build <binary> [overlay.json]
	(cd "$daemon" && GOFLAGS=-p=2 go test -c -tags simstop ${2:+-overlay="$2"} -o "$1" ./internal/agentsession/sim/)
}
control() { # control <name> <init body>
	printf '//go:build simstop\n\npackage sim\n\nfunc init() { %s }\n' "$2" >"$work/$1.go"
	printf '{"Replace":{"%s":"%s"}}\n' "$sim/zz_stopcontrol_test.go" "$work/$1.go" >"$work/$1.json"
	build "$work/$1.test" "$work/$1.json"
}
failures=0
expect() { # expect <case> <wanted line> <binary> <extra guest flags> [env...]
	local name=$1 want=$2 bin=$3 flags=$4
	shift 4
	echo "=== case: $name"
	# shellcheck disable=SC2086 # flags is a word list on purpose
	out=$(cd "$sim" && env -u LEGION_TEST_CGROUP_ROOT -u LEGION_TEST_PG_DSN -u LEGION_TEST_TOOLREAP -u TEST_TOTAL_SHARDS \
		"$@" "$bin" -test.run '^TestSimulationStop$' -test.v $flags 2>&1)
	code=$?
	echo "$out"
	echo "--- exit $code"
	if [ "$code" -ne 0 ] && grep -qF -- "$want" <<<"$out" && grep -q '^--- FAIL: TestSimulationStop' <<<"$out"; then
		echo "=== refused as wanted: $want"
	else
		echo "=== NOT REFUSED AS WANTED: $want"
		failures=$((failures + 1))
	fi
}

build "$work/guest.test" || exit 1
control omitted 'stopPlans = stopPlans[:len(stopPlans)-1]' || exit 1
control duplicated 'stopPlans = append(stopPlans, stopPlans[0])' || exit 1
all=(LEGION_TEST_CGROUP_ROOT=/sys/fs/cgroup LEGION_TEST_PG_DSN=postgres://unused LEGION_TEST_TOOLREAP=/bin/true)

expect "no environment" "need LEGION_TEST_CGROUP_ROOT" "$work/guest.test" ""
expect "cgroup root only" "need LEGION_TEST_PG_DSN" "$work/guest.test" "" LEGION_TEST_CGROUP_ROOT=/sys/fs/cgroup
expect "reaper missing" "need LEGION_TEST_TOOLREAP" "$work/guest.test" "" \
	LEGION_TEST_CGROUP_ROOT=/sys/fs/cgroup LEGION_TEST_PG_DSN=postgres://unused
expect "Bazel shards" "over TEST_TOTAL_SHARDS=2" "$work/guest.test" "" "${all[@]}" TEST_TOTAL_SHARDS=2
expect "sim parts" "over 2 parts" "$work/guest.test" "-sim-part-count=2" "${all[@]}"
expect "omitted schedule" "one was omitted, duplicated or renamed" "$work/omitted.test" "" "${all[@]}"
expect "duplicated schedule" "one was omitted, duplicated or renamed" "$work/duplicated.test" "" "${all[@]}"
echo "=== $failures case(s) not refused as wanted"
exit "$failures"
