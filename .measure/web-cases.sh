#!/usr/bin/env bash
# Runs the live socket's web tests as they are and with each change of .measure/controls/.
set -uo pipefail
root=$(git rev-parse --show-toplevel); cd "$root" || exit 1
/work/bin/rt-npm-cache bun install --frozen-lockfile >/tmp/install.log 2>&1 || { tail -20 /tmp/install.log; exit 1; }
one() { (cd packages/dispatch && bun run test:web web/src/api/live-socket.test.ts) >"/tmp/$1.log" 2>&1; status=$?
  echo "== $1 exit $status"; grep -E '^\(fail\)|^ *[0-9]+ (pass|fail)' "/tmp/$1.log"; return "$status"; }
bad=0
one as-it-is || { bad=1; tail -60 /tmp/as-it-is.log; }
for control in .measure/controls/*.diff; do
  name=$(basename "$control" .diff)
  git apply "$control" || { echo "$name does not apply"; bad=1; continue; }
  one "$name" && { echo "$name DOES NOT FAIL"; bad=1; }
  git apply -R "$control" || exit 1
done
(cd packages/dispatch && bun run typecheck) >/tmp/types.log 2>&1; echo "== typecheck exit $?"; tail -5 /tmp/types.log
bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/dispatch/web/src/api/ >/tmp/biome.log 2>&1; echo "== biome exit $?"; tail -8 /tmp/biome.log
exit "$bad"
