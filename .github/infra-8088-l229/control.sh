#!/usr/bin/env bash
# INFRA-8088 line 229 control, linux-sandbox side, run by
# .github/workflows/infra-8088-l229-linux-sandbox.yaml after setup-bazel has allowed user
# namespaces and put the linux-sandbox lines in ~/.bazelrc. HEAD_ROOT is the line 229 head's
# checkout, BASE_ROOT main e03b6e09's, OUT the directory the workflow uploads.
#
# Forcing, the same bytes in both trees (forcing.patch beside this script): a new
# planted_hang_test.go in packages/envoy/internal/cipher/secrets, whose TestPlantedHang prints its
# alarm, testwait's margin and each ancestor's pid, start ticks, comm, arguments 0 and 1 and
# TEST_TIMEOUT / LEGION_ACTION_DEADLINE_MS / LEGION_DEADLINE_END from its environ, then blocks
# outside testwait on <-make(chan struct{}); and `sleep 3` as bazel/sh/test-path.sh's line 2. Three
# rounds a side, alternating base then head, of bazel test --config=ci --nocache_test_results of the
# label under ~/.bazelrc's strategy, each keeping its bazel output, test.log, test.xml, BEP and
# undeclared outputs under rounds/<side>-<n>. Then judge.sh states each bar, the strategy held to
# linux-sandbox; its exit is the step's.
set -u
: "${HEAD_ROOT:?}" "${BASE_ROOT:?}" "${OUT:?}" "${RUNNER_TEMP:?}"
KIT=$(cd "$(dirname "$0")" && pwd)
BASE_REF=e03b6e09d5f415713264393cca3f42d2611d7483
HEAD_TREE=394b09d2df3e2fccc2dc1a8ffecb0bced1bbdb56
FORCING_SHA256=7de108f54539e8228f7f7dd02b31da1919271cce2508bfa449a9da0913397cc2
DISK_CACHE=$RUNNER_TEMP/l229-disk-cache
LABEL=//packages/envoy/internal/cipher/secrets:secrets_test
PACKAGE=packages/envoy/internal/cipher/secrets
STRATEGY=linux-sandbox
mkdir -p "$OUT/rounds" "$OUT/kit"
step() { printf '%s %s\n' "$(date -u +%H:%M:%S.%3NZ)" "$*" | tee -a "$OUT/steps.txt"; }
stop() { step "SETUP STOP: $*"; exit 3; }
machine() { # $1 file, $2 moment
	printf '%s %s nproc=%s loadavg=%s cpu_pressure_some=%s cpu_pressure_full=%s\n' \
		"$(date -u +%H:%M:%S.%3NZ)" "$2" "$(nproc)" "$(cut -d' ' -f1-3 /proc/loadavg)" \
		"$(sed -n 's/^some //p' /proc/pressure/cpu 2>/dev/null | tr ' ' ',' || echo none)" \
		"$(sed -n 's/^full //p' /proc/pressure/cpu 2>/dev/null | tr ' ' ',' || echo none)" >>"$1"
}
root_of() { if [ "$1" = base ]; then echo "$BASE_ROOT"; else echo "$HEAD_ROOT"; fi; }

HEAD_REF=$(git -C "$HEAD_ROOT" rev-parse HEAD) || stop "no git tree at $HEAD_ROOT"
[ "$(git -C "$HEAD_ROOT" rev-parse 'HEAD^{tree}')" = "$HEAD_TREE" ] || stop "the head is not the tree $HEAD_TREE"
[ "$(git -C "$BASE_ROOT" rev-parse HEAD)" = "$BASE_REF" ] || stop "base tree is $(git -C "$BASE_ROOT" rev-parse HEAD), not $BASE_REF"
[ "$(date +%z)" = +0000 ] || stop "the local time zone is $(date +%z), not UTC: the judge reads svcinit's time-of-day log lines as UTC"
unshare --user --map-root-user true || stop "this runner gives no unprivileged user namespace, so linux-sandbox cannot run"
grep -qx 'build --spawn_strategy=worker,linux-sandbox,local' "$HOME/.bazelrc" || stop "$HOME/.bazelrc does not name linux-sandbox: $(cat "$HOME/.bazelrc")"
cp "$KIT/forcing.patch" "$KIT/judge.sh" "$KIT/control.sh" "$HOME/.bazelrc" "$OUT/kit/"
echo "$FORCING_SHA256  $OUT/kit/forcing.patch" | sha256sum -c || stop "forcing.patch is not the pinned $FORCING_SHA256"
{
	echo "head=$HEAD_REF base=$BASE_REF forcing_sha256=$FORCING_SHA256 judge_sha256=$(sha256sum "$KIT/judge.sh" | cut -d' ' -f1) label=$LABEL strategy=$STRATEGY"
	echo "runner=${RUNNER_NAME:-} machine=$(uname -m) nproc=$(nproc) kernel=$(uname -r) bash=$BASH_VERSION tz=$(date +%Z%z) bazel=$(cd "$HEAD_ROOT" && bazel --version)"
	echo "kernel.apparmor_restrict_unprivileged_userns=$(sysctl -n kernel.apparmor_restrict_unprivileged_userns 2>&1) unshare --user --map-root-user true: ok"
	for root in "$BASE_ROOT" "$HEAD_ROOT"; do
		echo "$root $(git -C "$root" log -1 --format='%H %s') bazelversion=$(cat "$root/.bazelversion")"
	done
} | tee "$OUT/environment.txt"

for side in base head; do
	root=$(root_of "$side")
	(cd "$root" && git apply -p1 --verbose "$OUT/kit/forcing.patch") >"$OUT/forcing-apply-$side.txt" 2>&1 ||
		stop "forcing.patch does not apply to $side: $(cat "$OUT/forcing-apply-$side.txt")"
	sha256sum -c >"$OUT/forcing-patched-$side.sha256.txt" 2>&1 <<EOF || stop "$side's forced files are not the kit's: $(cat "$OUT/forcing-patched-$side.sha256.txt")"
1268532ea12b4d25c2b5cfc2e455c2cd35ca97d22d8f761db1e5ee27f1f4fb5b  $root/$PACKAGE/planted_hang_test.go
85750d3839b0dc20b514f4a7504ed34483b85bc1c59463f87f599713cb20cba5  $root/$PACKAGE/BUILD.bazel
8f3dc770f423553faa830a97a22efc4e7e6b692a136485d67bb7560e5264eed6  $root/bazel/sh/test-path.sh
EOF
	[ "$(sed -n 2p "$root/bazel/sh/test-path.sh")" = 'sleep 3' ] || stop "$side's test-path.sh line 2 is not sleep 3"
	git -C "$root" status --short >"$OUT/forcing-status-$side.txt"
	git -C "$root" diff >"$OUT/forcing-diff-$side.txt"
	sha256sum "$root/bazel/sh/test-path.sh" | tee -a "$OUT/environment.txt"
done

for side in base head; do
	cd "$(root_of "$side")" || stop "no $(root_of "$side")"
	step "build $side"
	bazel build --config=ci --disk_cache="$DISK_CACHE" "$LABEL" //bazel/sh:test_path_ci >"$OUT/build-$side.log" 2>&1 ||
		stop "bazel build in $side: $(tail -20 "$OUT/build-$side.log")"
done

for round in 1 2 3; do
	for side in base head; do
		root=$(root_of "$side")
		ref=$HEAD_REF
		[ "$side" = base ] && ref=$BASE_REF
		dir=$OUT/rounds/$side-$round
		mkdir -p "$dir"
		cd "$root" || stop "no $root"
		machine "$dir/machine.txt" before
		step "round $round $side: test"
		date +%s%3N >"$dir/start_ms"
		bazel test --config=ci --nocache_test_results --disk_cache="$DISK_CACHE" --test_output=errors \
			--build_metadata=COMMIT_SHA="$ref" --test_env=LEGION_BASE_SHA="$ref" \
			--build_event_json_file="$dir/bep.json" --nobuild_event_json_file_path_conversion "$LABEL" >"$dir/bazel.log" 2>&1
		status=$?
		date +%s%3N >"$dir/end_ms"
		machine "$dir/machine.txt" after
		echo "$status" >"$dir/exit"
		logs=$(bazel info --config=ci bazel-testlogs 2>/dev/null)/$PACKAGE/secrets_test
		cp "$logs/test.log" "$logs/test.xml" "$dir/" 2>>"$dir/copy.txt"
		if [ -e "$logs/test.outputs" ]; then
			cp -r "$logs/test.outputs" "$dir/outputs" 2>>"$dir/copy.txt"
			if [ -f "$dir/outputs/outputs.zip" ]; then
				python3 -c 'import sys, zipfile; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])' "$dir/outputs/outputs.zip" "$dir/outputs/unzipped" 2>>"$dir/copy.txt"
			fi
		fi
		step "round $round $side: bazel exit $status in $(($(<"$dir/end_ms") - $(<"$dir/start_ms"))) ms"
	done
done
for side in base head; do
	(cd "$(root_of "$side")" && bazel shutdown)
done

cd "$OUT" || exit 3
bash "$KIT/judge.sh" "$OUT" "$STRATEGY" | tee "$OUT/judge.txt"
exit "${PIPESTATUS[0]}"
