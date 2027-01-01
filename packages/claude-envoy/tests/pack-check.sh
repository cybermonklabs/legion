#!/usr/bin/env bash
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
