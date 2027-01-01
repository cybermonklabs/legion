#!/usr/bin/env bash
set -euo pipefail
patch=packages/dispatch/e2e/task-drawing/hiding-off.patch
snapshot=packages/dispatch/e2e/task-drawing/transitions-hiding-off.json
git apply "$patch"
trap 'git apply -R "$patch"' EXIT
if ! (
  cd packages/dispatch
  bun install --frozen-lockfile
  bun run build:contracts
  bun run build:web
  DISPATCH_E2E_CAPTURE_TRANSITIONS=1 DISPATCH_E2E_PROCESSES=2 \
    bun run e2e:multiprocess:run -- --workers=1 -g 'task drawing/transition' task-comment-drawing.multiprocess
); then
  git checkout -- "$snapshot"
  echo "capture failed; $snapshot left as committed" >&2
  exit 1
fi
bunx biome format --write "$snapshot"
echo "wrote $snapshot ($(jq length "$snapshot") steps), captured with $patch applied"
