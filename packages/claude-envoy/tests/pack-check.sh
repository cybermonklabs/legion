#!/usr/bin/env bash
# The two packs of //packages/claude-envoy:pack (ci.yaml's test-arm64 leg), as release.yaml's
# claude_envoy_build packs them, over the dist/ and legion/ the target built and checked in its
# copy first (scripts/verify-build.sh): the Claude Code plugin, whose manifest declares this
# tree's daemon API contract as `legion.daemonApiVersion` (scripts/daemon-contract.sh), as every
# pack writes it and .github/scripts/release-claude-envoy-version.sh does (the committed manifest
# names none, and the daemon built from this tree requires it); then the Codex plugin's package,
# built from the checked dist/, packed, and its skills checked.
#
# It rewrites package.json, so it runs in a copy of the package (the target's). It checks the
# Claude Code tarball's own dist/ and legion/ for private names, with the same community-skill
# exclusions as the release action. Both tarballs go to <destination>, by default the target's
# undeclared outputs, which the leg keeps in its bazel-bep artifact
# (.github/scripts/leg-evidence.sh).
#
# Usage: tests/pack-check.sh [destination]
. "$(dirname "${BASH_SOURCE[0]}")/../../../.github/scripts/ci-log-command.sh" || exit "$?"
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
  { { printf '%s' "the Claude Envoy tarball's package.json does not declare legion.daemonApiVersion $contract" | ci_log_command error || exit "$?"; }; exit 1; }

# Extract the packed bytes at their repository paths so the vendored client's path exception
# applies. The community plugins' skills are third-party text; all generated manifests and
# Legion's own skills, agents and hooks remain in the scan.
root=$(cd ../.. && pwd)
tree="$scratch/tree"
mkdir -p "$tree/packages/claude-envoy"
tar -xzf "${claude[0]}" -C "$tree/packages/claude-envoy" --strip-components=1 --wildcards \
  --exclude='package/legion/roles/*/superpowers/skills' \
  --exclude='package/legion/roles/*/compound-engineering/skills' package/dist package/legion
(
  cd "$tree"
  PRIVATE_NAME_SCAN_ROOT="$tree" PRIVATE_NAME_PUBLIC_ONLY=yes PRIVATE_NAME_TERMS= \
    "$root/.github/scripts/check-private-names.sh" packages/claude-envoy/dist packages/claude-envoy/legion
)

bun scripts/build.ts --codex-out "$scratch/codex-envoy" --dist dist
(cd "$scratch/codex-envoy" && bun pm pack --destination "$destination")
scripts/check-packed-skills.sh "$destination"/sjawhar-codex-envoy-*.tgz
