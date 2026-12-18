#!/usr/bin/env bash
# One side of a matched trial of R3's candidates, in a builds Job (legion-remote-test.sh --sh at
# the side's commit, with this script from the measurement branch through --second-ref): the named
# Bazel test targets, uncached, with CI's test configuration and a CI leg's cores, and no statement
# logging, so the targets' times are the side's own. Each target's test log and test.xml are kept.
# Never merged.
#
# Usage: bash "$RT_SECOND_ROOT/measure/trial.sh" <out dir> <cpus> <label>...
set -euo pipefail

out=$1
cpus=$2
shift 2
[ "$#" -gt 0 ] || { echo "trial.sh: no target named" >&2; exit 2; }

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
} | tee "$out/run.txt"

# As each CI leg does before its tests: main's history and the release tags, and the checkout's
# node_modules (ci-leg.sh cmd_prepare).
.github/scripts/fetch-main-history.sh 2>&1 | tee -a "$out/run.txt" || echo "history fetch failed" | tee -a "$out/run.txt"
bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -3 | tee -a "$out/run.txt" || echo "bun install failed" | tee -a "$out/run.txt"

bazel=(bazel --output_user_root=/work/bazel-root)
# The build first, so the test phase's start is the first test's.
"${bazel[@]}" build --config=ci --local_resources=cpu="$cpus" --build_tests_only "$@" > "$out/build.log" 2>&1 || {
  echo "build failed: $out/build.log" | tee -a "$out/run.txt"
  exit 1
}
echo "tests started $(date -u +%FT%T.%3NZ)" | tee -a "$out/run.txt"
# T2's own clusters live under /pgmem where the side's Job mounts it: every 5 s, each cluster's size
# in MiB, so the tmpfs a CI leg would need is read from the run.
sampler=
if [ -d /pgmem ]; then
  (while sleep 5; do
    printf '%s' "$(date -u +%T)"
    for c in /pgmem/pg-*; do [ -d "$c" ] && printf '\t%s=%s' "${c##*/}" "$(du -sm "$c" 2> /dev/null | cut -f1)"; done
    printf '\n'
  done) > "$out/pgmem.tsv" &
  sampler=$!
fi
# The WAL the Job's shared server writes, for R3's clone-strategy record: every 2 s its WAL position
# in bytes, so measure/wal.py reads the WAL over the test steps and over each binary's window. A
# target's own server's WAL is read from its log's checkpoint lines (test.outputs, copied below).
wal_sampler=
if PGPASSWORD=ci psql -h 127.0.0.1 -U postgres -Atqc 'select 1' > /dev/null 2>&1; then
  (while :; do
    PGPASSWORD=ci psql -h 127.0.0.1 -U postgres -AtqF $'\t' -c \
      "select to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.MS\"Z\"'), pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0')::bigint" 2> /dev/null
    sleep 2
  done) > "$out/wal.tsv" &
  wal_sampler=$!
fi
status=0
"${bazel[@]}" test --config=ci --nocache_test_results --local_resources=cpu="$cpus" --keep_going \
  --build_event_json_file="$out/bep.json" --nobuild_event_json_file_path_conversion \
  "$@" 2>&1 | tee "$out/bazel.log" || status=${PIPESTATUS[0]}
echo "tests ended $(date -u +%FT%T.%3NZ) bazel exit $status" | tee -a "$out/run.txt"
[ -z "$sampler" ] || kill "$sampler"
[ -z "$wal_sampler" ] || kill "$wal_sampler"

testlogs=$("${bazel[@]}" info --config=ci bazel-testlogs)
for label in "$@"; do
  package=${label#//}
  package=${package%%:*}/${label##*:}
  mkdir -p "$out/testlogs/$package"
  for f in test.log test.xml; do
    [ -f "$testlogs/$package/$f" ] && cp "$testlogs/$package/$f" "$out/testlogs/$package/$f"
  done
  for f in "$testlogs/$package"/test.outputs/*; do
    [ -f "$f" ] && cp "$f" "$out/testlogs/$package/"
  done
done
exit "$status"
