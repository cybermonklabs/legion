#!/usr/bin/env bash
# Run an unchanged checker against the declared history, never the ambient checkout.
# Usage: with-history.sh <facts.json runfile> -- <program runfile> [<argument>...]
set -euo pipefail

usage='usage: with-history.sh <facts.json> -- <program> [<argument>...]'
facts=${1:?$usage}
[ "${2:-}" = -- ] || { echo "$usage" >&2; exit 2; }
program=${3:?$usage}
shift 3
root=${TEST_SRCDIR:+$TEST_SRCDIR/_main}
root=${root:-$PWD}
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
if [ -n "${TEST_SRCDIR:-}" ]; then script_dir=$TEST_SRCDIR/_main/bazel/history; fi
[[ $facts == /* ]] || facts=$root/$facts
[[ $program == /* ]] || program=$root/$program

for name in "${!GIT_@}"; do unset "$name"; done
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ATTR_NOSYSTEM=1
export GIT_NO_REPLACE_OBJECTS=1 LC_ALL=C
scratch=$(mktemp -d "${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}/history.XXXXXX")
python3 "$script_dir/materialize.py" "$facts" "$scratch"
arguments=()
for argument in "$@"; do
  if [[ $argument == @* ]]; then
    file=$root/${argument#@}
    [ -f "$file" ] && [ -r "$file" ] || { echo "with-history.sh: cannot read argument file $file" >&2; exit 1; }
    # read returns 1 at EOF, just as checkout.sh's @file expansion does.
    read -r -d '' -a words < "$file" || true
    arguments+=("${words[@]}")
  else
    arguments+=("$argument")
  fi
done
cd "$scratch"
exec "$program" "${arguments[@]}"
