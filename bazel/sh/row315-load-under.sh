#!/usr/bin/env bash
# The shapes kit's --run_under: a recorded CPU and disk load beside the test, then
# //bazel/sh:test_path_ci as CI runs every test. The load is the cpu+io phase of the measurement:
# four busy loops, two loops that copy the test's runfiles tree as harness.sh does, and one loop
# that writes 1 GiB with fsync. Each loop ends with this process, so a test that Bazel stops at its
# timeout leaves no load behind for the next run.
set -uo pipefail

src=$TEST_SRCDIR/_main
wrapper=$$
loads=()

alive() { kill -0 "$wrapper" 2> /dev/null; }

stop_load() {
  local pid
  for pid in "${loads[@]}"; do kill -TERM -- "-$pid" 2> /dev/null; done
}
trap stop_load EXIT
trap 'exit 143' TERM

# Each loop gets a process group of its own, so stop_load ends a copy or a write it is in.
set -m
for _ in 1 2 3 4; do
  (while alive; do :; done) &
  loads+=($!)
done
for k in 1 2; do
  (while alive; do
    rm -rf "$TEST_TMPDIR/row315-load.$k"
    mkdir -p "$TEST_TMPDIR/row315-load.$k"
    cp -RL "$src/." "$TEST_TMPDIR/row315-load.$k/"
  done) &
  loads+=($!)
done
(while alive; do
  dd if=/dev/zero of="$TEST_TMPDIR/row315-load.dd" bs=1M count=1024 conv=fsync status=none
done) &
loads+=($!)
set +m

start=$(date +%s%N)
echo "row315 kit: load on at $(date -u +%T): 4 busy loops, 2 loops of cp -RL $src, 1 loop of dd 1 GiB with fsync"
"$TEST_SRCDIR/_main/bazel/sh/test_path_ci" "$@"
status=$?
echo "row315 kit: the test exited $status after $((($(date +%s%N) - start) / 1000000)) ms under load"
exit "$status"
