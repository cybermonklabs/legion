#!/usr/bin/env bash
# Measure the head checkout alone or compare two checkouts on the same test Postgres.
# Each test creates its own database. Full logs are left under the printed directory.
# Use a private server with PostgreSQL's durability defaults; the test launcher disables them.
set -euo pipefail

if [[ $# -lt 2 || $# -gt 3 ]]; then
	printf 'usage: %s {BASE_TREE|--head-only} HEAD_TREE [run|split]\n' "$0" >&2
	exit 2
fi
mode=${3-run}
case $mode in
	run|split) ;;
	*) printf 'mode must be run or split, got %s\n' "$mode" >&2; exit 2 ;;
esac
: "${LEGION_TEST_PG_DSN:?set LEGION_TEST_PG_DSN to the test Postgres server}"
export LEGION_TEST_PG_DSN

non_durable=$(psql -XAtw -v ON_ERROR_STOP=1 --dbname="$LEGION_TEST_PG_DSN" -c "
	SELECT name || '=' || current_setting(name)
	FROM unnest(ARRAY['fsync', 'synchronous_commit', 'full_page_writes']) AS settings(name)
	WHERE current_setting(name) <> 'on'
")
if [[ -n $non_durable ]]; then
	printf 'refusing a non-durable Postgres measurement:\n%s\n' "$non_durable" >&2
	exit 1
fi
printf 'Postgres durability: fsync=on, synchronous_commit=on, full_page_writes=on\n'

base=
if [[ $1 != --head-only ]]; then
	base=$(cd -- "$1" && pwd -P)
fi
head=$(cd -- "$2" && pwd -P)
work=$(mktemp -d "${TMPDIR:-/tmp}/harness-steps-pair.XXXXXX")
work=$(cd -- "$work" && pwd -P)
scratch=$work/scratch
# An interrupted parent must not remove its peers' files while they still use them.
trap 'wait; rm -rf -- "$scratch"' EXIT
printf 'Step logs: %s\n' "$work"
if [[ -n $base ]]; then
	mkdir -p "$scratch/barrier"
fi
e2e=internal/agentsession/e2e

build_side() (
	local side=$1 tree=$2 out=$work/$1 bin=$scratch/$1
	local rev dirty tracked=clean
	rev=$(git -C "$tree" rev-parse HEAD)
	dirty=$(git -C "$tree" status --porcelain --untracked-files=no)
	[[ -z $dirty ]] || tracked=dirty
	printf '%s tree: %s (HEAD %s, tracked files %s)\n' \
		"$side" "$tree" "$rev" "$tracked"
	cd -- "$tree/packages/daemon"
	local -x TMPDIR=$bin/tmp
	mkdir -p "$out" "$TMPDIR"
	if ! (
		go build -o "$bin/legion-harness" ./cmd/legion-harness &&
		go build -o "$bin/legion-toolwrap" ./cmd/legion-toolwrap &&
		go build -o "$bin/mockmodel" "./$e2e/mockmodel" &&
		go build -o "$bin/historyfixture" "./$e2e/historyfixture" &&
		go test -c -o "$bin/e2e.test" "./$e2e"
	) >"$out/build.log" 2>&1; then
		printf '%s build failed:\n' "$side" >&2
		cat "$out/build.log" >&2
		return 1
	fi
)

snapshot() {
	date -u +%FT%TZ
	cat /proc/loadavg /sys/fs/cgroup/cpu.stat
}

run_side() (
	local side=$1 other=$2 tree=$3 out=$work/$1 bin=$scratch/$1 status=0
	cd -- "$tree/packages/daemon/$e2e"
	export LEGION_HARNESS_E2E_HARNESS=$bin/legion-harness
	export LEGION_HARNESS_E2E_TOOLWRAP=$bin/legion-toolwrap
	export LEGION_HARNESS_E2E_MOCKMODEL=$bin/mockmodel
	export LEGION_HARNESS_E2E_HISTORYFIXTURE=$bin/historyfixture
	# Paired or head-only, the test runs the uninterrupted workloads (steps_long_test.go, stepLongFirst).
	export LEGION_HARNESS_E2E_UNINTERRUPTED=1
	if [[ -n $other ]]; then
		trap ': >"$scratch/barrier/$side.done"' EXIT
		export LEGION_HARNESS_E2E_PAIR_DIR=$scratch/barrier
		export LEGION_HARNESS_E2E_PAIR_SIDE=$side
		export LEGION_HARNESS_E2E_PAIR_OTHER=$other
	else
		unset LEGION_HARNESS_E2E_PAIR_DIR LEGION_HARNESS_E2E_PAIR_SIDE LEGION_HARNESS_E2E_PAIR_OTHER
	fi
	snapshot >"$out/before.log"
	local name="TestStepOverhead/$mode" filter="^TestStepOverhead$/^$mode\$"
	if "$bin/e2e.test" -test.list '^TestStepOverheadLongRun$' | grep -Fxq TestStepOverheadLongRun; then
		local suffix=${mode^}
		name="TestStepOverheadLong$suffix"
		filter="^$name\$"
	fi
	TMPDIR=$bin/tmp "$bin/e2e.test" -test.run "$filter" -test.v -test.timeout 3h >"$out/test.log" 2>&1 || status=$?
	if ((status == 0)) && ! grep -Eq "^ *--- PASS: $name " "$out/test.log"; then
		printf 'No completed %s reading\n' "$name" >>"$out/test.log"
		status=1
	fi
	if [[ -n $other ]]; then
		for workload in fresh read fixture deep; do
			if ((status == 0)) && [[ ! -f "$scratch/barrier/$side.$workload" ]]; then
				printf 'No paired reading reached the %s barrier\n' "$workload" >>"$out/test.log"
				status=1
			fi
		done
	fi
	snapshot >"$out/after.log"
	return "$status"
)

status=0
if [[ -n $base ]]; then
	sides=(base head)
	build_side base "$base"
	build_side head "$head"
	run_side base head "$base" &
	base_pid=$!
	run_side head base "$head" &
	head_pid=$!
	wait "$base_pid" || status=1
	wait "$head_pid" || status=1
else
	sides=(head)
	build_side head "$head"
	run_side head "" "$head" || status=1
fi

for side in "${sides[@]}"; do
	printf '\n%s before:\n' "$side"
	cat "$work/$side/before.log"
	printf '\n%s test:\n' "$side"
	cat "$work/$side/test.log"
	printf '\n%s after:\n' "$side"
	cat "$work/$side/after.log"
done
exit "$status"
