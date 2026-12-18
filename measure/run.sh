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
  cp -a "$testlogs/$package/." "$out/testlogs/$package/"
done
du -sh "$out" | tee -a "$out/run.txt"
exit "$status"
