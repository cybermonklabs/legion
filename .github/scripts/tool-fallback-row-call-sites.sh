#!/usr/bin/env bash
# Every row of .github/ci-tools.yaml printed beside the two call sites that read its digest: the
# line of the manifest that holds the literal, and what reads that row in an action, in the rig or
# in a ci_tool repository of MODULE.bazel (bazel/tools/repositories.bzl), which fetches the row's
# bytes held to that digest for the targets that run the tool. A row nothing reads fails the job,
# since its digest is then pinned and read by no install.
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

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
rows=$(ci_tools_rows)
unread=""
for row in $rows; do
  digest=$(ci_tools_digest "$row")
  echo "$row: sha256 $digest, of $(ci_tools_field "$row" digest_of)"
  pinned=$(grep -n "digest: $digest" .github/ci-tools.yaml || true)
  # The lines that read the row rather than every line that says its name: a
  # ci_tools_* call that names it, the `row=` an action assigns it to where the
  # call site names the row through a variable (.github/actions/setup-bun does), and the
  # `rows = {...}` line of a ci_tool repository, which names the row of each machine. The row's
  # name is matched whole there, quoted, so jj's row is not read by jj-aarch64's line alone.
  readers=$( {
    grep -rn -- "$row" .github/actions .github/scripts/ci-tools-proof.sh | grep -E 'ci_tools_|row=' || true
    grep -n -- "rows = {.*\"$row\"" MODULE.bazel | sed 's|^|MODULE.bazel:|' || true
  } )
  echo "  the manifest's own line:"
  printf '%s\n' "$pinned" | sed 's|^|    .github/ci-tools.yaml:|'
  echo "  what reads that row, in the action, the rig or a ci_tool repository:"
  printf '%s\n' "$readers" | sed 's|^|    |'
  { [ -n "$pinned" ] && [ -n "$readers" ]; } || unread="$unread $row"
done
if [ -n "$unread" ]; then
  echo "::error::nothing reads$unread, so that row's digest is pinned and read by no install" >&2
  exit 1
fi
