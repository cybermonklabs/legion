#!/usr/bin/env bash
set -euo pipefail

count() {
  local value
  value=$(awk '$1 == "oom_kill" { print $2; exit }' "$1" 2>/dev/null) || value=''
  if [[ $value =~ ^(0|[1-9][0-9]*)$ ]]; then printf '%s' "$value"; else printf null; fi
}

vmstat=$(count /proc/vmstat)
cgroup=null
if path=$(awk -F: '$1 == "0" && $2 == "" { print $3; exit }' /proc/self/cgroup) && [[ $path == /* ]]; then
  cgroup=$(count "/sys/fs/cgroup$path/memory.events")
fi

if (( $# == 0 )); then
  printf '%s %s\n' "$vmstat" "$cgroup"
else
  read -r vmstat_before cgroup_before < "$1"
  printf '{"vmstat":{"before":%s,"after":%s},"cgroup":{"before":%s,"after":%s},"control":"not_run"}\n' \
    "$vmstat_before" "$vmstat" "$cgroup_before" "$cgroup"
fi
