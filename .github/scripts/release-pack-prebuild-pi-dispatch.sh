#!/usr/bin/env bash
# Pre-build for the pi-dispatch content comparison. Replicates the publisher's
# release-pi-dispatch-manifest.sh and the package's bun build, so the packed
# tarball matches what the build job produces at the same version.
# release-pack-decision.sh saves and restores package.json.
set -euo pipefail

package_dir=${1:?package directory}
# staging_dir unused
version=${3:-}

repo_root=$(cd "$package_dir/../.." && pwd -P)

# Stamp version and point extensions at the packed bundle, as
# release-pi-dispatch-manifest.sh does (minus repository.url which is the
# same in the checkout and the publisher).
filter='.omp.extensions = ["dist/extension.js"]'
if [ -n "$version" ]; then
  filter=".version = \$v | $filter"
fi

jq --arg v "${version:-0}" "$filter" \
  "$package_dir/package.json" > "$package_dir/package.json.tmp"
mv "$package_dir/package.json.tmp" "$package_dir/package.json"

# Build the bundle, as the package's "build" script does.
(cd "$package_dir" && bun build src/extension.ts --outfile dist/extension.js --target bun --format esm)
# Build the dispatch CLI shim.
"$repo_root/packages/envoy-client/scripts/build-dispatch-cli.sh" "$package_dir/dist"
