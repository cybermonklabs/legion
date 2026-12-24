#!/usr/bin/env bash
# Every row of .github/ci-tools.yaml printed beside the two call sites that read its digest: the
# line of the manifest that holds the literal, and what reads that row: an action, the rig,
# .github/scripts/fetch-ci-tool.sh, the CI tools image's build, or a Bazel repository rule.
# A row nothing reads fails the job, since its digest is then pinned and read by no install.
#
# It reads the manifest; every file under .github/actions, .github/scripts/ci-tools-proof.sh,
# .github/scripts/fetch-ci-tool.sh (which the scripts and tests outside .github/actions fetch a
# row's tool with) and .github/ci-tools/ci-tools.Dockerfile (whose build installs gh from the gh
# row on amd64 and the gh-aarch64 row on arm64), for the ci_tools_* calls and `row=` lines that
# name a row; and MODULE.bazel and each file its `include("//<package>:<file>")` lines name, whose
# line `    row = "<row>",` names a row to a Bazel repository rule (bazel/ci_tools.bzl's
# ci_tools_archive) that fetches that row's archive.
#
# Who runs it: the step "Print every row beside the two call sites that read its digest" of
# .github/workflows/tool-fallback.yaml's tool-fallback job. It takes no argument. That job checks
# this repository out in its first step, above every step below it, so this script is in the
# checkout when the step runs.
#
# Run from the repository root: .github/scripts/tool-fallback-row-call-sites.sh
# CI runs it in tool-fallback.yaml's tool-fallback job, at the step "Print every row beside
# the two call sites that read its digest".
set -euo pipefail

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
rows=$(ci_tools_rows)
modules=(MODULE.bazel)
while IFS= read -r included; do
  modules+=("$included")
done < <(sed -n 's|^include("//\([^:"]*\):\([^"]*\)")$|\1/\2|p' MODULE.bazel | sed 's|^/||')
unread=""
for row in $rows; do
  digest=$(ci_tools_digest "$row")
  echo "$row: sha256 $digest, of $(ci_tools_field "$row" digest_of)"
  pinned=$(grep -n "digest: $digest" .github/ci-tools.yaml || true)
  # The lines that read the row rather than every line that says its name: a
  # ci_tools_* call that names it, and the `row=` an action, fetch-ci-tool.sh or the CI tools
  # image's build assigns it to where the call site names the row through a variable
  # (.github/actions/setup-bun does).
  readers=$(grep -rn -- "$row" .github/actions .github/scripts/ci-tools-proof.sh .github/scripts/fetch-ci-tool.sh \
    .github/ci-tools/ci-tools.Dockerfile | grep -E 'ci_tools_|row=' || true)
  # The line of MODULE.bazel or a file it includes that names the row to a Bazel repository rule,
  # matched whole, so a row never matches the line of another whose name it begins (nats-server,
  # nats-server-aarch64).
  bazel_reader=$(grep -Hnx -F -- "    row = \"$row\"," "${modules[@]}" || true)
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
