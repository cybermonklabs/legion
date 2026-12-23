#!/usr/bin/env bash
set -euo pipefail

url=$(.github/scripts/repo-paths.sh repository_url)
tar -xzOf packages/claude-envoy/*.tgz package/package.json \
  | jq -e --arg u "$url" '.repository.url == $u'
for manifest in package/package.json package/.claude-plugin/plugin.json \
  package/.omp-plugin/plugin.json; do
  tar -xzOf packages/claude-envoy/*.tgz "$manifest" \
    | jq -e --arg v "$VERSION" '.version == $v'
done
members=$(tar -tzf packages/claude-envoy/*.tgz)
for member in package/dist/envoy-channel.js \
  package/legion/roles/{architect,planner,implementer,tester,reviewer,merger,controller}/{legion,superpowers,compound-engineering}/.claude-plugin/plugin.json; do
  if ! grep -qxF "$member" <<<"$members"; then
    echo "::error::the packed tarball holds no $member, which the installed plugin runs from"
    exit 1
  fi
done
packages/claude-envoy/scripts/check-packed-skills.sh packages/claude-envoy/*.tgz
