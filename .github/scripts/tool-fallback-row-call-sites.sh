#!/usr/bin/env bash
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
  # ci_tools_* call that names it, and the `row=` an action assigns it to where the
  # call site names the row through a variable (.github/actions/setup-bun does).
  readers=$(grep -rn -- "$row" .github/actions .github/scripts/ci-tools-proof.sh \
    | grep -E 'ci_tools_|row=' || true)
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
