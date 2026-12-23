#!/usr/bin/env bash
# Re-record packages/dispatch/e2e/task-drawing/transitions-hiding-off.json, the expected editor state after
# each step of "Drawing transitions": what each key and input-method step does to the document and
# the selection when the task form's comment is SHOWN.
#
# It captures from this tree with comment hiding switched off, in the browser and the server both:
# it applies hiding-off.patch beside this script (task-comments.ts `cutScope` hides no comment,
# task-form-comment.ts `isTaskFormCommentParagraph` takes no paragraph, and the server's
# graph_excerpt_comments.go hides no excerpt comment), the same patch the hiding-off control applied.
# With no paragraph the form's, the editor's task-form plugin adds no decoration, so every html node
# is drawn shown; the capture asserts that for every step and records it. It then seeds each
# fixture through this tree's own stored-version hook, runs the transition rows with
# DISPATCH_E2E_CAPTURE_TRANSITIONS=1, which records each step's comparable document, selection and
# drawn html nodes, and writes the file. The patch is reverted on exit.
#
# The head hides the comment; its transition rows assert that each step leaves the document and the
# selection as recorded here, so hiding the comment changes nothing a key does.
#
# Run from the repository root with a clean tree, the PostgreSQL binaries on DISPATCH_E2E_PG_BIN.
set -euo pipefail
patch=packages/dispatch/e2e/task-drawing/hiding-off.patch
snapshot=packages/dispatch/e2e/task-drawing/transitions-hiding-off.json
git apply "$patch"
trap 'git apply -R "$patch"' EXIT
# A row that fails (a duplicate step key, a hidden node, any assertion) fails the capture, and the
# committed file is put back, so no partial capture is left behind.
if ! (
  cd packages/dispatch
  bun install --frozen-lockfile
  bun run build:contracts
  DISPATCH_OPENAPI_PREBUILT=1 bun run build:web
  DISPATCH_E2E_CAPTURE_TRANSITIONS=1 DISPATCH_E2E_PROCESSES=2 \
    bun run e2e:multiprocess:run -- --workers=1 -g 'task drawing/transition' task-comment-drawing.multiprocess
); then
  git checkout -- "$snapshot"
  echo "capture failed; $snapshot left as committed" >&2
  exit 1
fi
bunx biome format --write "$snapshot"
echo "wrote $snapshot ($(jq length "$snapshot") steps), captured with $patch applied"
