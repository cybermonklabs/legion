#!/usr/bin/env bash
# The program .bazelrc's --run_under runs every test under: it takes each directory of mise shims
# off PATH, then runs the test in its own place.
#
# A test finds the host's tools on the PATH it is given, which .bazelrc passes from the caller, and
# runs under a HOME of its own from below Bazel's output base, which on Linux sits by default inside
# the caller's real HOME. A mise shim is a link to mise under a tool's name, and mise picks the tool
# from the configs it finds under HOME and in the directories above the one it runs in. There it
# reads the caller's global config as a project config that nothing under the test's HOME trusts,
# and refuses to run ("Config files in ~/.config/mise/config.toml are not trusted"), and so does a
# shim the test's own children run with this PATH. Without the shims each name is answered by the
# real program elsewhere on PATH (an install directory `mise activate` put there, or the host's),
# as on a CI runner, whose PATH holds no shims and which this leaves as it is. A PATH that holds
# shims and no install directory leaves a test the host's programs alone.
#
# Usage (Bazel writes it): test-path.sh <test executable> [argument...]
set -euo pipefail

[ "$#" -gt 0 ] || { echo "test-path.sh: no test to run" >&2; exit 2; }
# Bazel names the test by its path from the runfiles directory, this program's working directory,
# where test-setup.sh alone would have run it by its absolute path; a test that runs itself again
# from another directory reads that path.
case $1 in /*) ;; *) set -- "$PWD/${1#./}" "${@:2}" ;; esac
incoming_path=${PATH:-}
incoming_path=${incoming_path#.:}
if [[ $incoming_path == /__legion_ci__:* ]]; then
  host_path=${incoming_path#*:}
  refuse=${TEST_SRCDIR:?}/_main/bazel/sh/test_path_refuse
  [ -x "$refuse" ] || { echo "test-path.sh: missing $refuse" >&2; exit 2; }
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
# The filter needs bash 4's associative arrays: an older bash (macOS's /bin/bash) runs the test as
# it is, and so does a find without GNU's -printf, whose listing is then empty.
if [ "${BASH_VERSINFO[0]}" -lt 4 ]; then exec "$@"; fi

IFS=: read -ra entries <<<"${PATH:-}"
directories=()
for entry in "${entries[@]}"; do
  if [[ $entry == /* ]]; then directories+=("$entry"); fi
done
# What each absolute entry holds, as one find over all of them reports it (a find per entry costs
# seconds on a loaded machine): `shim` for a link to a program named mise under a name that does
# not start with mise (mise run as `mise` is its CLI), `other` for any other entry. A directory
# that holds shims alone is mise's; an empty, missing or unreadable one holds neither and stays.
# -H lists the directory that an entry which is itself a link names. %H, the entry as given,
# starts with the `/` that ends the kind.
declare -A held=()
if [ "${#directories[@]}" -gt 0 ]; then
  while IFS= read -r -d '' record; do held[/${record#*/}]+=${record%%/*}; done < <(
    find -H "${directories[@]}" -mindepth 1 -maxdepth 1 \( -name 'mise*' -o ! -lname '*/mise' \) \
      -printf 'other%H\0' -o -printf 'shim%H\0' 2>/dev/null | LC_ALL=C sort -zu
  )
  # The listing's process can outlive its last line; reaped here, it is no child the test inherits.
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
# A PATH that holds no shims is left byte for byte.
if [ "$dropped" = true ]; then
  PATH=$(IFS=:; printf '%s' "${kept[*]}")
  export PATH
fi
exec "$@"
