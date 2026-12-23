#!/usr/bin/env bash
set -euo pipefail

tgz=("$RUNNER_TEMP"/codex-envoy-tarball/*.tgz)
url=$(.github/scripts/repo-paths.sh repository_url)
tar -xzOf "${tgz[0]}" package/package.json | jq -e --arg u "$url" '.repository.url == $u'
for manifest in package/package.json package/.codex-plugin/plugin.json; do
  tar -xzOf "${tgz[0]}" "$manifest" | jq -e --arg v "$VERSION" '.version == $v'
done
members=$(tar -tzf "${tgz[0]}")
for member in package/dist/envoy-channel.js package/dist/dispatch.js package/hooks/hooks.json; do
  if ! grep -qxF "$member" <<<"$members"; then
    echo "::error::the packed Codex tarball holds no $member, which the installed plugin runs from"
    exit 1
  fi
done
if ! grep -qxF package/bin/dispatch <<<"$members"; then
  echo "::error::the packed Codex tarball holds no package/bin/dispatch, the dispatch command a terminal runs"
  exit 1
fi
listing=$(tar -tvzf "${tgz[0]}" package/bin/dispatch)
[[ $listing != l* ]] || { echo "::error::the packed Codex tarball's package/bin/dispatch is a link, not the file a terminal runs"; exit 1; }
if [[ $listing != -??x??x??x* ]]; then
  echo "::error::the packed Codex tarball's package/bin/dispatch is not executable by every user: ${listing%% *}"
  exit 1
fi
if ! tar -xzOf "${tgz[0]}" package/package.json | jq -e '.bin.dispatch == "bin/dispatch"' >/dev/null; then
  echo "::error::the packed Codex tarball's package.json does not name bin/dispatch as its dispatch bin"
  exit 1
fi
packages/claude-envoy/scripts/check-packed-skills.sh "${tgz[0]}"
