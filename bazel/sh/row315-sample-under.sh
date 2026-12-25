#!/usr/bin/env bash
# The row 315 sample's --run_under: the shapes kit's load (row315-load-under.sh: four busy loops,
# two loops of cp -RL of the runfiles' main tree, one loop of dd 1 GiB with fsync) beside every
# run, the test under row315-sample.py, then test_path_ci as CI runs every test. Each loop ends
# with this process.
set -uo pipefail

src=$TEST_SRCDIR/_main
wrapper=$$
pgids=()

alive() { kill -0 "$wrapper" 2> /dev/null; }

set -m
for _ in 1 2 3 4; do
  (while alive; do :; done) &
  pgids+=($!)
done
for k in 1 2; do
  (while alive; do
    rm -rf "$TEST_TMPDIR/row315-load.$k"
    mkdir -p "$TEST_TMPDIR/row315-load.$k"
    cp -RL "$src/." "$TEST_TMPDIR/row315-load.$k/"
  done) &
  pgids+=($!)
done
(while alive; do
  dd if=/dev/zero of="$TEST_TMPDIR/row315-load.dd" bs=1M count=1024 conv=fsync status=none
done) &
pgids+=($!)
set +m
export ROW328_LOAD_PGIDS="${pgids[*]}"

echo "row315 kit: ${TEST_TARGET:-?} load on at $(date -u +%T): 4 busy loops, 2 loops of cp -RL $src, 1 loop of dd 1 GiB with fsync"
start=$(date +%s.%N)
python3 "$src/bazel/sh/row315-sample.py" "$src/bazel/sh/test_path_ci" "$@"
status=$?
end=$(date +%s.%N)
awk -v s="$start" -v e="$end" 'BEGIN { printf "row315 kit: the test exited '"$status"' after %d ms under load\n", (e - s) * 1000 }'

# Under relatime an access updates an inode's atime, through ext4's journal, only while that atime
# is not after its mtime or ctime, as on an inode made just now; an atime inside the run window and
# after the mtime is one such update. The kit's own copy loops walk the same runfiles links.
updated() {
  find "$1" -mindepth 1 \( -path "$TEST_TMPDIR/row315-load.*" -prune \) -o -printf '%y %A@ %T@\n' |
    awk -v s="$start" -v e="$end" '$2 >= s && $2 <= e && $2 > $3 { n[$1]++ } END { for (k in n) printf "%s %d; ", k, n[k] }'
}
echo "row315 sample: inodes whose atime the run updated (l link, d directory, f file):" \
  "runfiles main tree: $(updated "$src")" \
  "harness copy: $( [ -d "$TEST_TMPDIR/root" ] && updated "$TEST_TMPDIR/root" || echo none)"
echo "row315 sample: runfiles main tree $(find "$src" -type l | wc -l) links, $(find "$src" -type d | wc -l) directories;" \
  "mount $(findmnt -no FSTYPE,OPTIONS -T "$src")"
exit "$status"
