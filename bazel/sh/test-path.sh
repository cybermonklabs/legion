#!/usr/bin/env bash
set -euo pipefail

# The end of the test's Bazel timeout, which bazel/bun/runner.sh ends its budget by: this is the
# first process of every test, where TEST_TIMEOUT is still Bazel's own, before rules_itest's svcinit
# lowers it by the time a service test's servers took to start. Whole seconds, as macOS's date has
# no %N, from bash 5's EPOCHSECONDS or else the date of the system's own PATH (`command -p`), since
# the caller's PATH, which may hold mise shims, is filtered only below; a value already set, even
# empty, is kept, so the first process into the environment sets it.
if [ -z "${LEGION_TEST_END+set}" ] && [[ ${TEST_TIMEOUT:-} =~ ^[0-9]+$ ]]; then
  LEGION_TEST_END=$((${EPOCHSECONDS:-$(command -p date +%s)} + 10#$TEST_TIMEOUT))
  export LEGION_TEST_END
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
    # A name absent from the platform already fails without a stub.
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
