#!/bin/sh
set -u
if [ "${1-}" = --once ]; then
  max=$2 dest=$3 name=$4
  shift 4
  refused=0
  err=$(mktemp)
  for url in "$@"; do
    status=0
    timeout -k 5 $((max + 5)) curl -fsSL --connect-timeout 15 --max-time "$max" -o "$dest" "$url" 2> "$err" || status=$?
    cat "$err" >&2
    if [ "$status" -eq 0 ]; then
      rm -f "$err"
      echo "notice: $name from $url" >&2
      exit 0
    fi
    if grep -Eq '^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)' "$err"; then
      refused=$((refused + 1))
    fi
    rm -f "$dest"
    echo "notice: $name did not download from $url (exit $status)" >&2
  done
  rm -f "$err"
  if [ "$refused" -eq "$#" ]; then
    echo "notice: $name: every address gave an answer no retry changes" >&2
  fi
  exit 1
fi
max=$1 dest=$2 name=$3
shift 3
permanent='^notice: .*: every address gave an answer no retry changes$'
# shellcheck source=.github/scripts/ci-retry.sh
. "$(dirname -- "$0")/../../.github/scripts/ci-retry.sh"
retry $(($# * (max + 10) + 5)) "the worker notice source $name" sh "$0" --once "$max" "$dest" "$name" "$@"
