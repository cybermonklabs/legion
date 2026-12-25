#!/usr/bin/env bash
# The row 328 probe's --run_under. //:gazelle_test_loaded runs beside row 315's recorded cpu+io load:
# four busy loops, two loops that copy the runfiles' main tree as harness.sh does, and one loop that
# writes 1 GiB with fsync. Every target runs under row328-sample.py, then test_path_ci as CI runs
# every test. Each loop ends with this process.
set -uo pipefail

src=$TEST_SRCDIR/_main
wrapper=$$
pgids=()

alive() { kill -0 "$wrapper" 2> /dev/null; }

if [[ ${TEST_TARGET:-} == *gazelle_test_loaded ]]; then
  set -m
  for _ in 1 2 3 4; do
    (while alive; do :; done) &
    pgids+=($!)
  done
  for k in 1 2; do
    (while alive; do
      rm -rf "$TEST_TMPDIR/row328-load.$k"
      mkdir -p "$TEST_TMPDIR/row328-load.$k"
      cp -RL "$src/." "$TEST_TMPDIR/row328-load.$k/"
    done) &
    pgids+=($!)
  done
  (while alive; do
    dd if=/dev/zero of="$TEST_TMPDIR/row328-load.dd" bs=1M count=1024 conv=fsync status=none
  done) &
  pgids+=($!)
  set +m
  echo "row328: ${TEST_TARGET} at $(date -u +%T), load on: 4 busy loops, 2 loops of cp -RL $src, 1 loop of dd 1 GiB with fsync"
else
  echo "row328: ${TEST_TARGET:-?} at $(date -u +%T), no load"
fi
export ROW328_LOAD_PGIDS="${pgids[*]}"
workspace=$TEST_SRCDIR/gazelle_workspace
start=$(date +%s.%N)
python3 "$src/bazel/sh/row328-sample.py" "$src/bazel/sh/test_path_ci" "$@"
status=$?
end=$(date +%s.%N)
# Under relatime an access updates an inode's atime, through ext4's journal, only while that atime
# is not after its mtime, as on an inode made just now; an atime inside the run window is one such
# update that the test's own reads made.
in_window() { awk -v s="$start" -v e="$end" '$2 >= s && $2 <= e { n[$1]++ } END { for (k in n) printf "%s %d; ", k, n[k] }'; }
echo "row328: inodes whose atime the run updated: below gazelle_workspace (l link, d directory):" \
  "$(find "$workspace" -printf '%y %A@\n' | in_window) the files the links reach: $(find -L "$workspace" -type f -printf 'f %A@\n' | in_window)"
sample=$(find "$workspace" -type l -name '*.go' -print -quit)
echo "row328: a link's chain: $sample -> $(readlink "$sample") -> $(readlink "$(readlink "$sample")" 2> /dev/null || echo none)"
echo "row328: the workspace's mount: $(findmnt -no FSTYPE,OPTIONS -T "$workspace");" \
  "the files' mount: $(findmnt -no FSTYPE,OPTIONS -T "$(readlink -f "$sample")")"
echo "row328: gazelle_workspace: $(find "$workspace" -type l | wc -l) links," \
  "$(find "$workspace" -type d | wc -l) directories, $(find -L "$workspace" -type f | wc -l) files followed," \
  "$(find -L "$workspace" -type f -name '*.go' | wc -l) of them .go, $(du -sLb "$workspace" | cut -f1) bytes followed;" \
  "the runfiles' main tree: $(find -L "$src" -type f | wc -l) files"
exit "$status"
