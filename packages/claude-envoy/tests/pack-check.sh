#!/usr/bin/env bash
# The claude-envoy job's two packs (//packages/claude-envoy:pack), as release.yaml's
# claude_envoy_build packs them, over the dist/ and legion/ the target built and checked in its
# copy first (scripts/verify-build.sh): the Claude Code plugin, whose manifest declares this
# tree's daemon API contract as `legion.daemonApiVersion` (scripts/daemon-contract.sh), as every
# pack writes it and .github/scripts/release-claude-envoy-version.sh does (the committed manifest
# names none, and the daemon built from this tree requires it), and whose packed dist/ and legion/
# name nothing private; then the Codex plugin's package, built from the checked dist/, packed, and
# its skills checked.
#
# It rewrites package.json, so it runs in a copy of the package (the target's). Both tarballs go
# to <destination>, by default the target's undeclared outputs, which the job keeps with its test
# logs.
#
# Usage: tests/pack-check.sh [destination]
set -euo pipefail

destination=${1:-${TEST_UNDECLARED_OUTPUTS_DIR:?pack-check.sh: name a destination directory}}
cd "$(dirname "${BASH_SOURCE[0]}")/.."

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
contract=$(bash ../../scripts/daemon-contract.sh)
jq --argjson contract "$contract" '.legion.daemonApiVersion = $contract' package.json > "$scratch/package.json"
mv "$scratch/package.json" package.json
mkdir -p "$destination"
bun pm pack --destination "$destination"
claude=("$destination"/sjawhar-claude-envoy-*.tgz)
[ "${#claude[@]}" -eq 1 ] && [ -f "${claude[0]}" ] ||
  { echo "pack-check.sh: $destination holds no one sjawhar-claude-envoy tarball after the pack" >&2; exit 1; }
tar -xzOf "${claude[0]}" package/package.json |
  jq -e --argjson contract "$contract" '.legion.daemonApiVersion == $contract' > /dev/null ||
  { echo "::error::the Claude Envoy tarball's package.json does not declare legion.daemonApiVersion $contract" >&2; exit 1; }

# The packed plugin's dist/ and legion/ name nothing private: the private-name check that
# scripts/verify-build.sh leaves out, over the very bytes this pack tarred. As
# .github/actions/private-names-packed-plugin does for the release's tarball, the two are laid out
# at their repository path below a scan root of their own (PRIVATE_NAME_SCAN_ROOT), so the
# vendored NATS client's path exception holds and the check reads the tarball, not the build tree
# the pack read. A pull request's own workflow files run this target, so the check holds no term
# list and runs public-only.
checker=$PWD/../../.github/scripts/check-private-names.sh
scan_root="$scratch/packed"
mkdir -p "$scan_root/packages/claude-envoy"
tar -xzf "${claude[0]}" -C "$scan_root/packages/claude-envoy" --strip-components=1 package/dist package/legion
(cd "$scan_root" && PRIVATE_NAME_SCAN_ROOT=$scan_root PRIVATE_NAME_PUBLIC_ONLY=yes PRIVATE_NAME_TERMS='' \
  bash "$checker" packages/claude-envoy/dist packages/claude-envoy/legion)

bun scripts/build.ts --codex-out "$scratch/codex-envoy" --dist dist
(cd "$scratch/codex-envoy" && bun pm pack --destination "$destination")
scripts/check-packed-skills.sh "$destination"/sjawhar-codex-envoy-*.tgz
