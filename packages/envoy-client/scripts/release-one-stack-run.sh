#!/usr/bin/env bash
set -euo pipefail

web=${BUN_RUNNER_RUNFILE_ONLY_LOCAL_STACK_WEB_DIST:-}
if [[ -n "$web" ]]; then
  export DISPATCH_LOCAL_STACK_WEB_DIST="${TEST_SRCDIR:?The web build is read under TEST_SRCDIR}/$web"
fi
plugin=${BUN_RUNNER_RUNFILE_ONLY_LOCAL_STACK_CLAUDE_PLUGIN:-}
if [[ -z "${LOCAL_STACK_CLAUDE_PLUGIN:-}" && -n "$plugin" ]]; then
  export LOCAL_STACK_CLAUDE_PLUGIN="${TEST_SRCDIR:?The Claude Code plugin is read under TEST_SRCDIR}/$plugin"
fi
if [[ -n "${BUN_RUNNER_RUNFILE_ONLY_LOCAL_STACK_CHROMIUM_NETLINK:-}" ]]; then
  export DISPATCH_E2E_CHROMIUM_NETLINK="${TEST_SRCDIR:?The Chromium library is read under TEST_SRCDIR}/$BUN_RUNNER_RUNFILE_ONLY_LOCAL_STACK_CHROMIUM_NETLINK"
fi

if [[ "$#" -eq 0 ]]; then
  echo "release-one-stack-run.sh: name a lane file before its Bun test arguments" >&2
  exit 1
fi
lane=$1
shift
exec bun test --preload @legion/test-fixtures/row-deadline --timeout 45000 "$lane" "$@"
