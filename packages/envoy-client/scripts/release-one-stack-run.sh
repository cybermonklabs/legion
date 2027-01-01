#!/usr/bin/env bash
set -euo pipefail

pins=../envoy/scripts/dispatch-build-pins.txt
pin_of() {
  local key=$1 value
  value=$(sed -n "s/^$key=//p" "$pins")
  if [[ ! "$value" =~ ^[0-9a-f]{40}$ ]]; then
    echo "release-one-stack-run.sh: $pins sets $key to '$value', not a full commit sha" >&2
    exit 1
  fi
  printf '%s\n' "$value"
}
build_directory() {
  local caller=$1 runfile=$2 runfile_only=$3 directory=${!1:-} relative
  if [[ -z "$directory" ]]; then
    relative=${!runfile:-${!runfile_only:-}}
    if [[ -z "$relative" ]]; then
      echo "release-one-stack-run.sh: neither $caller nor $runfile names a declared build" >&2
      exit 1
    fi
    directory="${TEST_SRCDIR:?release-one-stack-run.sh reads runfiles under TEST_SRCDIR}/$relative"
  fi
  printf '%s\n' "$directory"
}
check_pin() {
  local directory=$1 caller=$2 key=$3 pin commit
  pin=$(pin_of "$key")
  commit=$(cat "$directory/COMMIT" 2>/dev/null || true)
  if [[ "$commit" != "$pin" ]]; then
    echo "release-one-stack-run.sh: $caller names $directory, a build of '${commit:-no COMMIT}', not $key $pin" >&2
    exit 1
  fi
}

dir=$(build_directory DISPATCH_RELEASE_ONE_BASE_BUILD RELEASE_ONE_BASE_RUNFILE BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_BASE)
check_pin "$dir" DISPATCH_RELEASE_ONE_BASE_BUILD RELEASE_ONE_BASE_COMMIT
if [[ ! -x "$dir/envoy-dispatch" ]]; then
  echo "release-one-stack-run.sh: the base build $dir holds no executable envoy-dispatch" >&2
  exit 1
fi
export DISPATCH_BASE_BINARY="$dir/envoy-dispatch"

covered=$(build_directory DISPATCH_COVERED_MIGRATIONS_BUILD COVERED_MIGRATIONS_RUNFILE BUN_RUNNER_RUNFILE_ONLY_COVERED_MIGRATIONS)
if [[ ! -x "$covered/envoy-dispatch" ]]; then
  echo "release-one-stack-run.sh: the covered-migrations build $covered holds no executable envoy-dispatch" >&2
  exit 1
fi
export DISPATCH_COVERED_MIGRATIONS_BINARY="$covered/envoy-dispatch"

web=${RELEASE_ONE_WEB_DIST:-${BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_WEB_DIST:-}}
if [[ -n "$web" ]]; then
  export DISPATCH_RELEASE_ONE_WEB_DIST="${TEST_SRCDIR:?RELEASE_ONE_WEB_DIST is read under TEST_SRCDIR}/$web"
fi
plugin=${RELEASE_ONE_CLAUDE_PLUGIN_RUNFILE:-${BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_CLAUDE_PLUGIN:-}}
if [[ -z "${RELEASE_ONE_CLAUDE_PLUGIN:-}" && -n "$plugin" ]]; then
  export RELEASE_ONE_CLAUDE_PLUGIN="${TEST_SRCDIR:?RELEASE_ONE_CLAUDE_PLUGIN_RUNFILE is read under TEST_SRCDIR}/$plugin"
fi
if [[ -n "${BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_CHROMIUM_NETLINK:-}" ]]; then
  export DISPATCH_E2E_CHROMIUM_NETLINK="${TEST_SRCDIR:?The Chromium library is read under TEST_SRCDIR}/$BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_CHROMIUM_NETLINK"
fi

if [[ "$#" -eq 0 ]]; then
  echo "release-one-stack-run.sh: name a lane file before its Bun test arguments" >&2
  exit 1
fi
lane=$1
shift
exec bun test --preload @legion/test-fixtures/row-deadline --timeout 45000 "$lane" "$@"
