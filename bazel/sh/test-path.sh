#!/usr/bin/env bash
set -euo pipefail

[ "$#" -gt 0 ] || {
  echo "test-path.sh: no test to run" >&2
  exit 2
}
case $1 in
  /*) ;;
  *) set -- "$PWD/${1#./}" "${@:2}" ;;
esac
action_deadline() {
  local pid=$$ setup='' parent comm='' anchor stat argument started uptime='' now spent ticks_per_second=100 warning=''
  local -a fields
  [ -z "${LEGION_ACTION_DEADLINE_MS:-}" ] && ((BASH_VERSINFO[0] >= 5)) && [[ ${TEST_TIMEOUT:-} =~ ^[1-9][0-9]*$ ]] || return 0
  while [[ $pid =~ ^[1-9][0-9]*$ ]] && IFS= read -r stat 2>/dev/null <"/proc/$pid/stat"; do
    read -ra fields <<<"${stat##*)}"
    argument=''
    { IFS= read -r -d '' _ && IFS= read -r -d '' argument; } 2>/dev/null <"/proc/$pid/cmdline" || true
    if [[ $argument == *tools/test/test-setup.sh ]]; then
      setup=$pid
      break
    fi
    pid=${fields[1]:-}
  done
  [ -n "$setup" ] || return 0
  parent=${fields[1]:-}
  IFS= read -r comm 2>/dev/null <"/proc/$parent/comm" || true
  anchor=$parent
  if [[ $comm != linux-sandbox && $comm != process-wrapper ]]; then
    anchor=$setup
    warning="test-path.sh: the parent of test-setup.sh, process $parent ($comm), is neither linux-sandbox nor process-wrapper, so LEGION_ACTION_DEADLINE_MS counts from test-setup.sh's own start"
  fi
  IFS= read -r stat 2>/dev/null <"/proc/$anchor/stat" || return 0
  read -ra fields <<<"${stat##*)}"
  started=${fields[19]:-}
  now=${EPOCHREALTIME/[.,]/}
  read -r uptime _ 2>/dev/null </proc/uptime || return 0
  [[ $started =~ ^[0-9]+$ && $uptime =~ ^[0-9]+\.[0-9][0-9]$ ]] || return 0
  spent=$((10#${uptime/./} * 10 - started * 1000 / ticks_per_second))
  ((spent >= 0 && spent <= TEST_TIMEOUT * 1000)) || return 0
  export LEGION_ACTION_DEADLINE_MS=$((now / 1000 - spent + TEST_TIMEOUT * 1000 - 1000))
  [ -z "$warning" ] || printf '%s\n' "$warning" >&2
}
action_deadline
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
