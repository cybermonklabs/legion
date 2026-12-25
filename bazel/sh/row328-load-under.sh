#!/usr/bin/env bash
# Row 328's control --run_under. Beside every run it starts the shapes kit's load
# (ROW328_BUSY_LOOPS busy loops, four by default, ROW328_COPY_LOOPS loops of cp -RL of the runfiles'
# main tree, two by default, one loop of dd 1 GiB with fsync) and ROW328_FSYNC_WRITERS loops that
# each rewrite a 4 KiB file with fsync, all under ROW328_LOAD_DIR
# so the load stays on the disk when the sandbox base is in memory. The test runs under
# row328-sample.py, then test_path_ci as CI runs every test. Each loop ends with this process.
set -uo pipefail

src=$TEST_SRCDIR/_main
load=${ROW328_LOAD_DIR:-$TEST_TMPDIR}/row328-load.$$
writers=${ROW328_FSYNC_WRITERS:-0}
copies=${ROW328_COPY_LOOPS:-2}
busy=${ROW328_BUSY_LOOPS:-4}
wrapper=$$
pgids=()

alive() { kill -0 "$wrapper" 2> /dev/null; }

mkdir -p "$load" 2> /dev/null || load=$TEST_TMPDIR/row328-load.$$
mkdir -p "$load"
set -m
for _ in $(seq "$busy"); do
  (while alive; do :; done) &
  pgids+=($!)
done
for k in $(seq "$copies"); do
  (while alive; do
    rm -rf "$load/copy.$k"
    mkdir -p "$load/copy.$k"
    cp -RL "$src/." "$load/copy.$k/"
  done) &
  pgids+=($!)
done
(while alive; do
  dd if=/dev/zero of="$load/big.dd" bs=1M count=1024 conv=fsync status=none
done) &
pgids+=($!)
for w in $(seq "$writers"); do
  (mkdir -p "$load/w.$w"
  n=0
  while alive; do
    n=$(((n + 1) % 64))
    dd if=/dev/zero of="$load/w.$w/f.$n" bs=4k count=1 conv=fsync status=none
  done) &
  pgids+=($!)
done
set +m
export ROW328_LOAD_PGIDS="${pgids[*]}"

echo "row328 load: ${TEST_TARGET:-?} at $(date -u +%T): $busy busy loops, $copies loops of cp -RL $src," \
  "1 loop of dd 1 GiB with fsync, $writers loops of dd 4 KiB with fsync, under $load ($(findmnt -no FSTYPE -T "$load"))"
echo "row328 env: TMPDIR=${TMPDIR-unset} TEST_TMPDIR=$TEST_TMPDIR HOME=${HOME-unset};" \
  "sandbox $(findmnt -no TARGET,FSTYPE,OPTIONS -T "$TEST_SRCDIR"); TEST_TMPDIR $(findmnt -no TARGET,FSTYPE -T "$TEST_TMPDIR");" \
  "/tmp $(findmnt -no TARGET,FSTYPE -T /tmp); /dev/shm $(df -B1M --output=used,size /dev/shm | tail -1) MiB used/size"
start=$(date +%s.%N)
python3 "$src/bazel/sh/row328-sample.py" "$src/bazel/sh/test_path_ci" "$@"
status=$?
end=$(date +%s.%N)
awk -v s="$start" -v e="$end" 'BEGIN { printf "row328 kit: the test exited '"$status"' after %d ms under load\n", (e - s) * 1000 }'

# Under relatime an access updates an inode's atime, through the file system's journal where it
# has one, only while that atime is not after its mtime or ctime, as on an inode made just now; an
# atime inside the run window and after the mtime is one such update.
updated() {
  find "$@" -printf '%y %A@ %T@\n' 2> /dev/null |
    awk -v s="$start" -v e="$end" '$2 >= s && $2 <= e && $2 > $3 { n[$1]++ } END { for (k in n) printf "%s %d; ", k, n[k] }'
}
tree=$src
[ -d "$TEST_SRCDIR/gazelle_workspace" ] && tree=$TEST_SRCDIR/gazelle_workspace
sample=$(find "$tree" -type l -name 'MODULE.bazel' -print -quit)
[ -n "$sample" ] || sample=$(find "$tree" -type l -print -quit)
target=$(readlink "$sample")
second=none
if [[ $target == */execroot/_main/* ]]; then
  second=${target%%/execroot/_main/*}/execroot/_main/${TEST_SRCDIR#*/execroot/_main/}
fi
echo "row328 hops: $sample -> $target -> $(readlink "$target" 2> /dev/null || echo 'a file')"
echo "row328 atime updated in the run (l link, d directory, f file):" \
  "sandbox tree $(findmnt -no FSTYPE -T "$tree"): $(updated "$tree")" \
  "| execroot runfiles tree $( [ -d "$second" ] && echo "$(findmnt -no FSTYPE -T "$second"): $(updated "$second")" || echo none)" \
  "| files the links reach: $(updated -L "$tree" -type f)"
[ ! -d "$TEST_TMPDIR/root" ] || echo "row328 harness copy $(findmnt -no FSTYPE -T "$TEST_TMPDIR/root"): $(updated "$TEST_TMPDIR/root")"
exit "$status"
