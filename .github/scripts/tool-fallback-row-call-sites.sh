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
  readers=$(grep -rn -- "$row" .github/actions .github/scripts/ci-tools-proof.sh .github/scripts/fetch-ci-tool.sh \
    .github/ci-tools/ci-tools.Dockerfile | grep -E 'ci_tools_|row=' || true)
  bazel_reader=$(grep -Hnx -F -- "    row = \"$row\"," MODULE.bazel || true)
  if [ -n "$bazel_reader" ]; then
    readers=${readers:+$readers$'\n'}$bazel_reader
  fi
  echo "  the manifest's own line:"
  printf '%s\n' "$pinned" | sed 's|^|    .github/ci-tools.yaml:|'
  echo "  what reads that row: an action, the rig, fetch-ci-tool.sh, the CI tools image or Bazel:"
  printf '%s\n' "$readers" | sed 's|^|    |'
  { [ -n "$pinned" ] && [ -n "$readers" ]; } || unread="$unread $row"
done
if [ -n "$unread" ]; then
  echo "::error::nothing reads$unread, so that row's digest is pinned and read by no install" >&2
  exit 1
fi
