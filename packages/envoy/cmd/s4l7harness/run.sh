#!/bin/bash
# s4 tester driver (INFRA-6812, tester scratch, never merged). Runs at the repository root of the
# tester branch in a legion-remote-test pod: builds the harness, a zstd stand-in and the
# codegraph-bases binary under test, then runs the scenarios of one group.
#   bash packages/envoy/cmd/s4l7harness/run.sh <group>
# With --second-ref, the binary under test is built from RT_SECOND_ROOT (an earlier commit), and
# the harness and the zstd stand-in from this tree.
set -u
group=${1:?group}
out=$(mktemp -d)
mkdir -p "$out/bin"
export PATH="$out/bin:$PATH"
echo "S4T GROUP $group at $(date -u +%Y-%m-%dT%H:%M:%SZ) tree=$(git rev-parse HEAD 2>/dev/null || echo unknown)"
(cd packages/envoy &&
  go build -o "$out/bin/zstd" ./cmd/s4l7harness/zstdshim &&
  go build -o "$out/harness" ./cmd/s4l7harness &&
  go build -o "$out/cgb-head" ./cmd/codegraph-bases) || { echo "S4T BUILD-FAILED head"; exit 70; }
bin=$out/cgb-head
if [ -n "${RT_SECOND_ROOT:-}" ]; then
  echo "S4T SECOND-ROOT $RT_SECOND_ROOT commit=$(git -C "$RT_SECOND_ROOT" rev-parse HEAD 2>/dev/null || echo unknown)"
  (cd "$RT_SECOND_ROOT/packages/envoy" && go build -o "$out/cgb-second" ./cmd/codegraph-bases) || { echo "S4T BUILD-FAILED second"; exit 70; }
  bin=$out/cgb-second
fi
echo "S4T BIN $bin sha256=$(sha256sum "$bin" | cut -d' ' -f1)"
run() {
  for s in "$@"; do
    "$out/harness" -bin "$bin" -scenario "$s"
    echo "S4T HARNESS-EXIT $s $?"
  done
}
case $group in
head)
  run s1-stderr s1-stderr-update s2a-writebytes s2b-invariant-planted s2b-invariant-code \
    s4a-control s4a-withdrawn s4b-partial s4b-partial-other s4-outright \
    s5-path s5-nodeoptions s5-accepted \
    s6-render s6-init s6-seeded s6-badsetting s6-ctl-withdraw s6-ctl-update \
    s8-other-tree s8-planted-tree s8-own-tree s9-fresh s9-mixed
  ;;
head2)
  run s1-stderr-update s4a-control s4a-withdrawn s4b-partial s4b-partial-other s4-outright
  ;;
ctl-s1) run s1-stderr s1-stderr-update ;;
ctl-s2) run s2a-writebytes s2b-invariant-planted s2b-invariant-code ;;
ctl-s8s9) run s8-other-tree s8-planted-tree s8-own-tree s9-fresh s9-mixed ;;
s10) run s10-target s10-supplied ;;
s3)
  echo "S4T CGROUP-MEMBERSHIP BEGIN"
  cat /proc/self/cgroup
  echo "S4T CGROUP-MEMBERSHIP END"
  v1grp=$(awk -F: '{n=split($2,c,","); for(i=1;i<=n;i++) if (c[i]=="memory") print $3}' /proc/self/cgroup)
  v2grp=$(awk -F: '$1=="0" && $2=="" {print $3}' /proc/self/cgroup)
  for f in "/sys/fs/cgroup/memory$v1grp/memory.limit_in_bytes" /sys/fs/cgroup/memory/memory.limit_in_bytes \
    "/sys/fs/cgroup$v2grp/memory.max" /sys/fs/cgroup/memory.max /sys/fs/cgroup/cpu.max "/sys/fs/cgroup$v2grp/memory.peak"; do
    if [ -r "$f" ]; then echo "S4T CGROUP-FILE $f $(cat "$f")"; else echo "S4T CGROUP-FILE $f unreadable"; fi
  done
  # The file the builder reads (measure.go cgroupMemoryFile): v1 memory controller line, else the v2 line.
  if [ -n "$v1grp" ]; then limitfile="/sys/fs/cgroup/memory$v1grp/memory.limit_in_bytes"; else limitfile="/sys/fs/cgroup$v2grp/memory.max"; fi
  limit=$(cat "$limitfile" 2>/dev/null || echo unreadable)
  echo "S4T LIMIT-FILE $limitfile value=$limit"
  echo "S4T NPROC $(nproc)"
  echo "S4T NODE $(command -v node) $(node --version)"
  echo "S4T NODE-DEFAULT heap_size_limit=$(node -e 'console.log(require("v8").getHeapStatistics().heap_size_limit)')"
  "$out/harness" -bin "$bin" -scenario s3-bound-ok | tee "$out/s3.out"
  echo "S4T HARNESS-EXIT s3-bound-ok ${PIPESTATUS[0]}"
  run s3-bound-134
  if [[ $limit =~ ^[0-9]+$ ]]; then
    x=$(python3 -c "L=$limit; B=3*(L//4)+3*(L%4)//4; print(B//(3*2**20))")
    echo "S4T POD-COMPUTED limit=$limit share_mib=$x"
    echo "S4T NODE-AT-COMPUTED max-old-space-size=$x heap_size_limit=$(node --max-old-space-size="$x" -e 'console.log(require("v8").getHeapStatistics().heap_size_limit)')"
  fi
  seen=$(sed -n 's/^S4T REC NODE_OPTIONS=--max-old-space-size=\([0-9]*\)$/\1/p' "$out/s3.out" | head -1)
  echo "S4T NODE-AT-ENGINE-SHARE max-old-space-size=$seen heap_size_limit=$(NODE_OPTIONS=--max-old-space-size=$seen node -e 'console.log(require("v8").getHeapStatistics().heap_size_limit)')"
  ;;
esac
echo "S4T GROUP-END $group at $(date -u +%Y-%m-%dT%H:%M:%SZ)"
