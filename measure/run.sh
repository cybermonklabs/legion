#!/usr/bin/env bash
# One measurement run in a builds Job (legion-remote-test.sh --sh, at this branch's commit): the
# named Bazel test targets, uncached, with CI's test configuration, and each target's test logs
# and undeclared outputs (the PostgreSQL server's statement and checkpoint log among them) copied
# to <out dir>, which the runner's --artifacts stores. Never merged.
#
# Usage: measure/run.sh <out dir> <cpus> <label>...
#   <cpus> is Bazel's --local_resources=cpu, the cores of a CI leg's runner.
set -euo pipefail

out=$1
cpus=$2
shift 2
[ "$#" -gt 0 ] || { echo "run.sh: no target named" >&2; exit 2; }

bin=/work/measure-bin
mkdir -p "$bin" "$out"
# The bazelisk row of .github/ci-tools.yaml; it fetches the Bazel that .bazelversion names.
curl -fsSL --retry 3 -o "$bin/bazel" \
  https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $bin/bazel" | sha256sum -c -
chmod 755 "$bin/bazel"
export PATH="$bin:$PATH"

{
  echo "commit $(git rev-parse HEAD)"
  echo "nproc $(nproc)"
  echo "cpu.max $(cat /sys/fs/cgroup/cpu.max 2> /dev/null || echo unread)"
  echo "memory.max $(cat /sys/fs/cgroup/memory.max 2> /dev/null || echo unread)"
  echo "started $(date -u +%FT%TZ)"
} | tee "$out/run.txt"

# As each CI leg does before its tests: main's history and the release tags, without their files,
# which the two-build targets read for the previous release.
.github/scripts/fetch-main-history.sh 2>&1 | tee -a "$out/run.txt" || echo "history fetch failed" | tee -a "$out/run.txt"
# As each CI leg's prepare step does (ci-leg.sh cmd_prepare): the checkout's node_modules, which
# the two-build targets' CLI bundle reads.
bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -3 | tee -a "$out/run.txt" || echo "bun install failed" | tee -a "$out/run.txt"

bazel=(bazel --output_user_root=/work/bazel-root)
status=0
"${bazel[@]}" test --config=ci --nocache_test_results --nozip_undeclared_test_outputs \
  --local_resources=cpu="$cpus" --keep_going \
  --build_event_json_file="$out/bep.json" --nobuild_event_json_file_path_conversion \
  "$@" 2>&1 | tee "$out/bazel.log" || status=${PIPESTATUS[0]}
echo "ended $(date -u +%FT%TZ) bazel exit $status" | tee -a "$out/run.txt"

testlogs=$("${bazel[@]}" info --config=ci bazel-testlogs)
for label in "$@"; do
  package=${label#//}
  package=${package%%:*}
  [ -d "$testlogs/$package" ] || { echo "no test logs for $package" | tee -a "$out/run.txt"; continue; }
  mkdir -p "$out/testlogs/$package"
  # Bazel's output directories are read-only, so their modes stay behind.
  cp -R --no-preserve=mode,ownership "$testlogs/$package/." "$out/testlogs/$package/" ||
    echo "copy of $package test logs failed" | tee -a "$out/run.txt"
done

# The shared server's log, the one the external targets used through LEGION_TEST_PG_DSN: its files
# are in the PostgreSQL container's data directory, which this user cannot read, so the server
# reads them out (pg_ls_logdir, pg_read_binary_file), in pieces of 32 MiB.
if [ -n "${LEGION_TEST_PG_DSN:-}" ] &&
  names=$(psql "$LEGION_TEST_PG_DSN" -XAt -c 'select name from pg_ls_logdir() order by name' 2> "$out/shared-log.err"); then
  mkdir -p "$out/shared-server"
  for name in $names; do
    size=$(psql "$LEGION_TEST_PG_DSN" -XAt -c "select size from pg_ls_logdir() where name = '$name'")
    : > "$out/shared-server/$name"
    offset=0
    while [ "$offset" -lt "$size" ]; do
      psql "$LEGION_TEST_PG_DSN" -XAt -c "select encode(pg_read_binary_file('log/$name', $offset, 33554432), 'base64')" |
        base64 -d >> "$out/shared-server/$name"
      offset=$((offset + 33554432))
    done
    echo "shared server log $name $(stat -c %s "$out/shared-server/$name") of $size bytes" | tee -a "$out/run.txt"
  done
else
  echo "shared server log not read: $(cat "$out/shared-log.err" 2> /dev/null)" | tee -a "$out/run.txt"
fi
du -sh "$out" | tee -a "$out/run.txt"
# The reading, here beside the logs, since they run to gigabytes; the logs stay in <out dir> too.
echo "reader $(sha256sum measure/read.py)" | tee -a "$out/run.txt"
python3 measure/seed_sql.py . "$out/seed-sql.json" > "$out/seed-sql.txt" 2>&1 ||
  echo "seed statements exit $?" | tee -a "$out/run.txt"
python3 measure/read.py "$out" "$out/reading.json" --shapes "$out/shapes.tsv" > "$out/reading.txt" 2>&1 ||
  echo "reader exit $?" | tee -a "$out/run.txt"
exit "$status"
