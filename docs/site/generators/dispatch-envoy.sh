#!/usr/bin/env bash
# Installs the reference pages of the envoy command under dispatch/reference/envoy/, the section
# whose envoy.md describes Envoy. envoy-refgen, the envoy package built with the envoyrefgen tag,
# writes them with cobra/doc from the command tree that envoy runs. Their links between pages are
# absolute site paths under the docs base that .github/scripts/repo-paths.sh derives, since the
# site's link check refuses a relative link.
set -euo pipefail

content_dir="${1:?usage: dispatch-envoy.sh <content dir>}"
docs_base=$("$(dirname "${BASH_SOURCE[0]}")/../../../.github/scripts/repo-paths.sh" docs_base)
out="$content_dir/dispatch/reference/envoy"
rm -rf "$out"
mkdir -p "$out"
envoy-refgen "$out" "$docs_base/dispatch/reference/envoy/"
if ! compgen -G "$out/envoy_*.md" >/dev/null; then
  echo "dispatch-envoy.sh: envoy-refgen wrote no envoy_*.md page into $out" >&2
  exit 1
fi
