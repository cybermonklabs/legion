#!/bin/sh
# shellcheck shell=bash

legion_runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-$0.runfiles}}
legion_bash_path=
if [ -n "${TEST_SRCDIR:-}${RUNFILES_DIR:-}${TEST_TARGET:-}${RUNFILES_MANIFEST_FILE:-}" ] || [ -d "$legion_runfiles" ]; then
  # shellcheck source=/dev/null
  . "$legion_runfiles/_main/bazel/sh/runtime.sh" || exit
  legion_bash_bootstrap "$@"
elif [ -z "${BASH_VERSION:-}" ] || [ "${BASH##*/}" = sh ]; then
  exec bash "$0" "$@"
fi
set -euo pipefail

incoming_path=${PATH:-}
if [ -n "$legion_bash_path" ]; then incoming_path=${incoming_path#"$legion_bash_path:"}; fi
incoming_path=${incoming_path#.:}

[ "$#" -gt 0 ] || {
  echo "test-path.sh: no test to run" >&2
  exit 2
}
case $1 in
  /*) ;;
  *) set -- "$PWD/${1#./}" "${@:2}" ;;
esac
runtime_path=${legion_bash_path:+$legion_bash_path:}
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
  export PATH="$runtime_path$blocked:$host_path"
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
