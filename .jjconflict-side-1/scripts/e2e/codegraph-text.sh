#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
for tool in bun git flock; do
  if ! command -v "$tool" >/dev/null; then
    printf 'fail setup: %s is not on PATH\n' "$tool" >&2
    exit 1
  fi
done
if [[ ${LEGION_OMP_PATH:-} != /* || ! -f $LEGION_OMP_PATH || ! -x $LEGION_OMP_PATH ]]; then
  echo 'fail setup: LEGION_OMP_PATH must name an absolute executable file' >&2
  exit 1
fi
if [[ ! -x /opt/codegraph/bin/codegraph || ! -d $root/node_modules ]]; then
  echo "fail setup: need /opt/codegraph/bin/codegraph and the checkout's node_modules (run bun install)" >&2
  exit 1
fi
export CODEGRAPH_TEXT_CALLER_DIR="$PWD"
cd "$root"
exec bun scripts/e2e/codegraph-text.ts "$@"
