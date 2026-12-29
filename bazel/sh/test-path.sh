#!/usr/bin/env bash
set -euo pipefail

layout_target=${TEST_TARGET:-}
layout_target=${layout_target#@@}
layout_target=${layout_target#@}
if [[ ${LAYOUT_CPU_PROBE_ACTIVE:-} != 1 && $layout_target =~ ^//packages/dispatch:e2e_layout_shard_(2|20)$ ]]; then
  LAYOUT_CPU_PROBE_ACTIVE=1 exec python3 -B - "$0" "$@" <<'LAYOUT_CPU_PROBE'
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import time

if len(os.sched_getaffinity(0)) != 4:
    raise SystemExit('layout CPU sample requires four available CPUs')
paths = [line.removeprefix('0::/') for line in Path('/proc/self/cgroup').read_text().splitlines()
         if line.startswith('0::/')]
if len(paths) != 1:
    raise SystemExit('layout CPU sample requires a unified cgroup')
group = Path(paths[0])
if not re.fullmatch(r'sandbox_[0-9]+\.scope', group.name) or not re.fullmatch(
    r'blaze_[0-9]+_spawns\.slice', group.parent.name
):
    raise SystemExit('layout CPU sample requires a dedicated Bazel spawn cgroup')
cpu_stat = Path('/sys/fs/cgroup') / group / 'cpu.stat'


def cpu_counters():
    fields = dict(line.split() for line in cpu_stat.read_text().splitlines())
    return [int(fields[key]) for key in ('usage_usec', 'user_usec', 'system_usec')]


initial, initial_user, initial_system = cpu_counters()
print(f'LAYOUT_CPU_SOURCE cgroup-v2 {cpu_stat.parent.stat().st_ino}', file=sys.stderr, flush=True)
begin = time.monotonic()
child = subprocess.Popen(['/bin/bash', *sys.argv[1:]], stdin=subprocess.DEVNULL)
previous_time = begin
previous_cpu = initial
for second in range(1, 61):
    try:
        child.wait(timeout=max(0, begin + second - time.monotonic()))
    except subprocess.TimeoutExpired:
        pass
    else:
        break
    if child.poll() is not None:
        break
    cpu, _, _ = cpu_counters()
    if cpu < previous_cpu:
        raise SystemExit('layout CPU counter went backwards within its cgroup')
    now = time.monotonic()
    print(f'LAYOUT_SAMPLE {now-begin:.6f} {now-previous_time:.6f} {(cpu-previous_cpu)/1e6:.6f}', file=sys.stderr, flush=True)
    previous_time, previous_cpu = now, cpu
status = child.wait()
final, user, system = cpu_counters()
if final < previous_cpu or user < initial_user or system < initial_system:
    raise SystemExit('layout CPU counter went backwards at test exit')
print(f'LAYOUT_CPU {(user-initial_user)/1e6:.6f} {(system-initial_system)/1e6:.6f}', file=sys.stderr, flush=True)
print('LAYOUT_SAMPLE_END ' + json.dumps({'elapsed': time.monotonic()-begin, 'status': status}), file=sys.stderr, flush=True)
sys.exit(status if status >= 0 else 128-status)
LAYOUT_CPU_PROBE
fi

[ "$#" -gt 0 ] || {
  echo "test-path.sh: no test to run" >&2
  exit 2
}
case $1 in
  /*) ;;
  *) set -- "$PWD/${1#./}" "${@:2}" ;;
esac
incoming_path=${PATH:-}
incoming_path=${incoming_path#.:}
if [[ $incoming_path == /__legion_ci__:* ]]; then
  host_path=${incoming_path#*:}
  refuse=${TEST_SRCDIR:?}/_main/bazel/sh/test_path_refuse
  [ -x "$refuse" ] || {
    echo "test-path.sh: missing $refuse" >&2
    exit 2
  }
  blocked=$(mktemp -d "${TEST_TMPDIR:?}/undeclared-tools.XXXXXX")
  for tool in actionlint bazel bun bunx changie claude codex crane gh go gofmt helm jj lake lean \
    node npm npx omp patch pg_dump pg_restore pg_ctl pg_isready initdb postgres psql \
    pulumi quint shellcheck squawk tar tmux uv watchman yq; do
    if PATH="$host_path" command -v "$tool" >/dev/null; then
      ln -s "$refuse" "$blocked/$tool"
    fi
  done
  export PATH="$blocked:$host_path"
  exec "$@"
fi
if [ "${BASH_VERSINFO[0]}" -lt 4 ]; then exec "$@"; fi

IFS=: read -ra entries <<<"${PATH:-}"
directories=()
for entry in "${entries[@]}"; do
  if [[ $entry == /* ]]; then directories+=("$entry"); fi
done
declare -A held=()
if [ "${#directories[@]}" -gt 0 ]; then
  while IFS= read -r -d '' record; do
    held["/${record#*/}"]+=${record%%/*}
  done < <(
    find -H "${directories[@]}" -mindepth 1 -maxdepth 1 \( -name 'mise*' -o ! -lname '*/mise' \) \
      -printf 'other%H\0' -o -printf 'shim%H\0' 2>/dev/null | LC_ALL=C sort -zu
  )
  wait "$!" 2>/dev/null || true
fi
kept=()
dropped=false
for entry in "${entries[@]}"; do
  if [[ $entry == /* && ${held[$entry]:-} == shim ]]; then
    dropped=true
  else
    kept+=("$entry")
  fi
done
if [ "$dropped" = true ]; then
  PATH=$(
    IFS=:
    printf '%s' "${kept[*]}"
  )
  export PATH
fi
exec "$@"
