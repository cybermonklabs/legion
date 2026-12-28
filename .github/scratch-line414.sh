#!/usr/bin/env bash
set -uo pipefail
out=$RUNNER_TEMP/line414; mkdir -p "$out"
P=//packages/envoy/internal/dispatch/telemetry
lscpu | grep -E 'Model name|^CPU\(s\)|Thread|L3' | tee "$out/machine.txt"; free -m | tee -a "$out/machine.txt"
sudo sysctl kernel.task_delayacct=1
common=(--config=ci --remote_download_minimal "--repo_env=LEGION_BASE_SHA=$BASE" "--test_env=LEGION_BASE_SHA=$BASE" "--build_metadata=COMMIT_SHA=$(git rev-parse HEAD)" --jobs=64 --local_resources=clickhouse_test=4)
small=$(bazel query "attr(size, small, tests($P:all) except attr(tags, manual, tests($P:all)))" 2> "$out/query.log")
containers=$(grep telemetry_containers_ <<< "$small"); echo "SMALL $(wc -w <<< "$small") CONTAINERS $(wc -w <<< "$containers")"
bazel build "${common[@]}" $containers > "$out/build.log" 2>&1; rc=$?; echo "BUILD EXIT=$rc after $SECONDS s"; [ "$rc" = 0 ] || { tail -40 "$out/build.log"; exit 9; }
stat() { awk '/^cpu /{print $2+$3+$4+$7+$8, $5, $6, $9}' /proc/stat; }
phase() {
  local name=$1 rc=0 began=$(date +%s); shift; local d=$out/$name; mkdir -p "$d/logs"; stat > "$d/stat.before"
  bazel test "${common[@]}" --jobs=8 --nocache_test_results --test_output=errors --test_timeout=60,300,900,4200 --build_event_json_file="$d/bep.json" "$@" > "$d/bazel.log" 2>&1 || rc=$?
  stat > "$d/stat.after"
  (cd "$(bazel info bazel-testlogs 2> /dev/null)/packages/envoy/internal/dispatch/telemetry" && find . -name test.log -newermt "@$began" | tar -cf - -T -) | tar -xf - -C "$d/logs"
  echo "PHASE $name EXIT=$rc seconds=$(($(date +%s) - began))"; grep -aE '^//.*(FAILED|TIMEOUT)' "$d/bazel.log" | cut -c1-160
}
one=$P:telemetry_containers_step_run_launch_test
phase alone-warm --test_env=LINE414_ALONE=1 --test_timeout=300 --local_test_jobs=1 --runs_per_test=4 "$one"
for n in 1 2 3 4; do sync; echo 3 | sudo tee /proc/sys/vm/drop_caches > /dev/null; phase "alone-cold-$n" --test_env=LINE414_ALONE=1 --test_timeout=300 --test_env=TEST_RUN_NUMBER=$n --local_test_jobs=1 "$one"; done
for f in $(find "$out"/alone-* -name test.log | sort); do echo "${f#"$out"/}"; grep -ao 'ALONE.*' "$f" | awk '$2 <= 2 || $2 == 10'; done
for n in $ORDER; do phase "group-$n" --local_resources=clickhouse_test=$n $containers; done
