#!/usr/bin/env bash
set -euo pipefail

script=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)/steps-pair.sh
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/steps-pair-test.XXXXXX")
work=$(cd -- "$work" && pwd -P)
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/home"
export HOME="$work/home" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ALLOW_PROTOCOL=file

for side in base head; do
	mkdir -p "$work/$side/packages/daemon/internal/agentsession/e2e"
	env -i PATH=/usr/bin:/bin HOME="$HOME" GIT_CONFIG_NOSYSTEM=1 git init -q "$work/$side"
	env -i PATH=/usr/bin:/bin HOME="$HOME" GIT_CONFIG_NOSYSTEM=1 git -C "$work/$side" \
		-c user.name=Fixture -c user.email=fixture@example.invalid commit --allow-empty -qm fixture
done

# The database and compiler are not needed to exercise the driver's scratch ownership.
printf '#!/bin/sh\nexit 0\n' >"$work/bin/psql"
# Bazel's Linux sandbox does not expose the host's cgroup accounting.
cat >"$work/bin/cat" <<'EOF'
#!/usr/bin/env bash
if [[ $# == 2 && $1 == /proc/loadavg && $2 == /sys/fs/cgroup/cpu.stat ]]; then
	/usr/bin/cat "$1"
	printf 'usage_usec 1\n'
else
	exec /usr/bin/cat "$@"
fi
EOF
cat >"$work/bin/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
case $1 in
	build) shift ;;
	test) [[ $2 = -c ]]; shift 2 ;;
	*) exit 2 ;;
esac
[[ $# = 3 && $1 = -o ]]
out=$2
printf 'build evidence for %s\n' "${out##*/}"
: >"$TMPDIR/compiler-output"
if [[ $PAIR_CASE = build-failure && $PWD = */head/packages/daemon && $out = */historyfixture ]]; then
	printf 'fixture compiler failure\n' >&2
	exit 3
fi
if [[ $out = */e2e.test ]]; then
	cp "$PAIR_TEST_PROGRAM" "$out"
else
	printf '#!/bin/sh\nexit 0\n' >"$out"
fi
chmod +x "$out"
EOF
cat >"$work/program" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ -x $LEGION_HARNESS_E2E_LEGION && -x $LEGION_HARNESS_E2E_TOOLWRAP &&
   -x $LEGION_HARNESS_E2E_MOCKMODEL && -x $LEGION_HARNESS_E2E_HISTORYFIXTURE ]]
: >"$TMPDIR/test-output"
: >"$LEGION_HARNESS_E2E_PAIR_DIR/$LEGION_HARNESS_E2E_PAIR_SIDE.deep"
if [[ $PAIR_CASE = test-failure && $LEGION_HARNESS_E2E_PAIR_SIDE = head ]]; then
	printf 'fixture test failure\n'
	exit 4
fi
printf '    --- PASS: TestStepOverhead/run (0.0s)\n'
EOF
chmod +x "$work/bin/psql" "$work/bin/go" "$work/bin/cat"

fail() { printf 'FAIL: %s\n' "$*" >&2; return 1; }
check() {
	local scenario=$1 expected=$2 status=0 logs side leftovers
	local tmp="$work/$scenario"
	mkdir "$tmp"
	env -i HOME="$HOME" GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ALLOW_PROTOCOL=file \
		PATH="$work/bin:/usr/bin:/bin" TMPDIR="$tmp" LEGION_TEST_PG_DSN=unused \
		PAIR_CASE="$scenario" PAIR_TEST_PROGRAM="$work/program" \
		bash "$script" "$work/base" "$work/head" run >"$tmp/output.log" 2>&1 || status=$?
	if [[ $status != "$expected" ]]; then
		cat "$tmp/output.log" >&2
		fail "$scenario: exited $status, expected $expected"
		return 1
	fi
	local -a runs=("$tmp"/harness-steps-pair.*)
	logs=$(sed -n 's/^Pair logs and binaries: //p' "$tmp/output.log")
	if [[ ${#runs[@]} != 1 || ! -d $logs || $logs != "${runs[0]}" ]]; then
		fail "$scenario: benchmark output did not name the run log directory"
		return 1
	fi
	for side in base head; do
		[[ -s $logs/$side/build.log ]] || { fail "$scenario: missing $side build log"; return 1; }
		if [[ $scenario != build-failure ]]; then
			[[ -s $logs/$side/before.log && -s $logs/$side/test.log && -s $logs/$side/after.log &&
				-f $logs/barrier/$side.deep ]] || { fail "$scenario: missing $side benchmark evidence"; return 1; }
		fi
	done
	case $scenario in
		build-failure) grep -q 'fixture compiler failure' "$logs/head/build.log" || return 1 ;;
		test-failure) grep -q 'fixture test failure' "$logs/head/test.log" || return 1 ;;
	esac
	leftovers=$(find "$logs" -type f ! -name '*.log' ! -path "$logs/barrier/*" -print)
	if [[ -n $leftovers ]]; then
		fail "$scenario: retained generated scratch after exit: $leftovers"
		return 1
	fi
	printf 'PASS: %s retained logs without generated scratch\n' "$scenario"
}

failed=0
check success 0 || failed=1
check build-failure 1 || failed=1
check test-failure 1 || failed=1
exit "$failed"
