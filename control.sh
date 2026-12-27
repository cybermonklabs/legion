#!/usr/bin/env bash
# Line 315, //:check_private_names under a disk load, on ci's own runner with its own disk scheduler (flake rules, section 4). The sides take turns on this one runner, each with all 4 CPUs, as in ci.
# Before each run N readers of random 1 MiB blocks keep the disk busy alone for LEAD seconds, then every tracked file of both checkouts leaves the page cache, then the side runs beside the readers.
# One pair beside 4 readers, the setting of the counted control (run 52118745014). At the head one bazel
# test names the five parts, and their tag cpu:4 makes them run one at a time.
set -uo pipefail
root=$PWD out=$PWD/out F=$PWD/tools/force.py; mkdir -p "$out/runs"
part=$(findmnt -no SOURCE -T "$root"); disk=$(lsblk -no PKNAME "$part" | head -1); disk=${disk:-${part##*/}}
echo "runner: cpus $(nproc) $(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2), kernel $(uname -r), $(free -g | awk 'NR==2{print $2}') GiB"
echo "disk $disk under $root: scheduler $(cat /sys/block/$disk/queue/scheduler), nr_requests $(cat /sys/block/$disk/queue/nr_requests), $(cat /sys/block/$disk/device/model 2>/dev/null | tr -s ' '), $(df -h "$root" | tail -1 | tr -s ' ')"
cd head && . .github/scripts/ci-tools.sh || exit 70
version=$(ci_tools_field bazel version) && digest=$(ci_tools_digest bazel) || exit 70
bin=$root/bazel-bin home=$root/bazelisk; mkdir -p "$bin" "$home/downloads/sha256/$digest/bin" "$home/downloads/metadata/bazelbuild" &&
  ci_tools_fetch bazelisk "$bin/bazel" && chmod +x "$bin/bazel" && ci_tools_fetch bazel "$home/downloads/sha256/$digest/bin/bazel" && chmod +x "$home/downloads/sha256/$digest/bin/bazel" &&
  printf '%s' "$digest" >"$home/downloads/metadata/bazelbuild/bazel-$version-linux-x86_64" || exit 70
cd "$root"; export BAZELISK_HOME=$home PATH=$bin:$PATH
labels() { [ "$1" = head ] && echo //:check_private_names_{dispatch_server,envoy,daemon,dispatch_web,rest} || echo //:check_private_names; }
for s in base head; do (cd $s && bazel build --config=ci --norun_validations $(labels $s)) >"$out/build-$s.log" 2>&1 || { echo "build $s failed"; tail -n 30 "$out/build-$s.log"; exit 70; }; (cd $s && git rev-parse HEAD); done
dd if=/dev/zero of=load.bin bs=4M count=2048 oflag=direct status=none; sync
code=0
one() { # TAG SIDE READERS
  local d=$out/runs/$1-$2-R$3 pid='' smp alive=0 l tl; mkdir -p "$d"; (cd $2 && bazel info --config=ci >/dev/null 2>&1; bazel info --config=ci bazel-testlogs 2>/dev/null) >"$d/testlogs"
  python3 "$F" sample "$d/disk.txt" "$disk" & smp=$!; [ "$3" = 0 ] || { setsid python3 "$F" load load.bin "$3" & pid=$!; sleep "$LEAD"; }
  python3 "$F" evict base head >/dev/null; echo "$(python3 "$F" cached $2 40)" >"$d/cache.txt"; echo "$EPOCHREALTIME" >"$d/t0"
  (cd $2 && bazel test --config=ci --norun_validations --nocache_test_results --test_output=all --build_event_json_file="$d/bep.json" $(labels $2)) >"$d/bazel.log" 2>&1; code=$?; echo $code >"$d/code"
  [ -z "$pid" ] || { alive=$(($(pgrep -g $pid | wc -l) - 1)); kill -- -$pid; wait $pid 2>/dev/null; }; kill $smp; wait $smp 2>/dev/null
  for l in $(labels $2); do tl=$(cat "$d/testlogs")/${l#//:}/test.log; echo "${l#//:} $(stat -L -c %.Y "$tl")" >>"$d/ends.txt"; cp -L "$tl" "$d/${l#//:}.log"; done
  echo "== $1 $2 readers=$3 alive=$alive exit=$code $(sed 's/\x1b\[[0-9;]*m//g' "$d/bazel.log" | grep -aE '^//:check_private_names[a-z_]* +(PASSED|FAILED|TIMEOUT|\(cached)' | tr -s ' ' | sed 's#^//:check_private_names##' | paste -sd';')$(python3 tools/times.py "$d" "$d/t0")"
  python3 - "$d" <<'PY'
import sys
d=sys.argv[1]; t0=float(open(d+'/t0').read()); r=[l.split() for l in open(d+'/disk.txt')]; r=[(float(x[0])-t0,int(x[1]),int(x[3]),float(x[5])) for x in r]
for n,w in (("the load alone, last 20 s",[x for x in r if -22<x[0]<=-2]),("the run",[x for x in r if x[0]>0])):
    if w: print(f"   {n}: {sum(x[1] for x in w)/len(w):.0f} reads/s, {sum(x[2] for x in w)/len(w):.0f} MB/s, {sum(x[3] for x in w)/len(w):.1f} ms a read; cache before: {open(d+'/cache.txt').read().strip()}")
PY
}
for s in base head; do one warm $s 0; one cold $s 0; done
one pair base 4; one pair head 4
exit 0
