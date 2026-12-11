#!/usr/bin/env bash
# Every row of .github/ci-tools.yaml printed beside the two call sites that read its digest: the
# line of the manifest that holds the literal, and what reads that row: an action, the rig, or a
# Bazel repository rule.
# A row nothing reads fails the job, since its digest is then pinned and read by no install.
#
# It reads the manifest; every file under .github/actions and .github/scripts/ci-tools-proof.sh,
# for the ci_tools_* calls and `row=` lines that name a row; and MODULE.bazel, whose line
# `    row = "<row>",` names a row to a Bazel repository rule (bazel/ci_tools.bzl's
# ci_tools_archive) that fetches that row's archive.
#
# Who runs it: the step "Print every row beside the two call sites that read its digest" of
# .github/workflows/ci-job-tool-fallback.yaml's tool-fallback job;
# .github/ci-notes/ci-job-tool-fallback.md#why-every-row-is-printed-beside-the-two-call-sites-that-read-its-digest
# says why one literal is the evidence. It takes no argument. That job checks this repository
# out in its first
# step, above every step below it, so this script is in the checkout when the step runs.
#
# Run from the repository root: .github/scripts/tool-fallback-row-call-sites.sh
# CI runs it in ci-job-tool-fallback.yaml's tool-fallback job, at the step "Print every row beside
# the two call sites that read its digest".
set -euo pipefail

# This script downloads nothing itself: `ci_tools_rows`, `ci_tools_digest` and `ci_tools_field`
# read .github/ci-tools.yaml off this checkout, and the source lookups read this tree. The action
# and rig scan stays outside the row loop, so those paths are walked once rather than per row.
# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
rows=$(ci_tools_rows)
unread=""
# Every line of an action or of the rig that reads a row, read once for the whole run rather than
# once per row: the walk of those two trees finds the same lines whichever row is being printed,
# and each row's own lines are selected out of this text below.
# The lines that read the row rather than every line that says its name: a ci_tools_* call that
# names it, and the `row=` an action assigns it to where the call site names the row through a
# variable (.github/actions/setup-bun does).
reader_lines=$(grep -rn -E 'ci_tools_|row=' \
  .github/actions .github/scripts/ci-tools-proof.sh || true)
for row in $rows; do
  digest=$(ci_tools_digest "$row")
  echo "$row: sha256 $digest, of $(ci_tools_field "$row" digest_of)"
  pinned=$(grep -n "digest: $digest" .github/ci-tools.yaml || true)
  readers=$(printf '%s\n' "$reader_lines" | grep -F -- "$row" || true)
  # The line of MODULE.bazel that names the row to a Bazel repository rule, matched whole, so a
  # row never matches the line of another whose name it begins (nats-server, nats-server-aarch64).
  bazel_reader=$(grep -Hnx -F -- "    row = \"$row\"," MODULE.bazel || true)
  if [ -n "$bazel_reader" ]; then
    readers=${readers:+$readers$'\n'}$bazel_reader
  fi
  echo "  the manifest's own line:"
  printf '%s\n' "$pinned" | sed 's|^|    .github/ci-tools.yaml:|'
  echo "  what reads that row, in an action, the rig or a Bazel repository rule:"
  printf '%s\n' "$readers" | sed 's|^|    |'
  { [ -n "$pinned" ] && [ -n "$readers" ]; } || unread="$unread $row"
done
if [ -n "$unread" ]; then
  echo "::error::nothing reads$unread, so that row's digest is pinned and read by no install" >&2
  exit 1
fi
