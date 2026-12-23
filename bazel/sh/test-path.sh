#!/usr/bin/env bash
set -euo pipefail

[ "$#" -gt 0 ] || { echo "test-path.sh: no test to run" >&2; exit 2; }
case $1 in /*) ;; *) set -- "$PWD/${1#./}" "${@:2}" ;; esac
if [ "${BASH_VERSINFO[0]}" -lt 4 ]; then exec "$@"; fi

IFS=: read -ra entries <<<"${PATH:-}"
directories=()
for entry in "${entries[@]}"; do
  if [[ $entry == /* ]]; then directories+=("$entry"); fi
done
declare -A held=()
if [ "${#directories[@]}" -gt 0 ]; then
  while IFS= read -r -d '' record; do held[/${record#*/}]+=${record%%/*}; done < <(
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
  PATH=$(IFS=:; printf '%s' "${kept[*]}")
  export PATH
fi
exec "$@"
