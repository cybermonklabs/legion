#!/usr/bin/env bash
set -euo pipefail

[[ $# -eq 1 ]] || { echo 'usage: release-legion-cli-image-assets.sh <directory>' >&2; exit 2; }
directory=$1
fail() { echo "::error::$*" >&2; exit 1; }

if [[ -z $(jq -r '.binaries | keys[]' .github/legion-cli.json) ]]; then
  echo 'The list names no Legion CLI binary, so the image takes none.'
  exit 0
fi
version=$(jq -r '.legion_cli.resolved_version // ""' <<< "${RELEASE_PLAN:?}")
[[ -n $version ]] || fail 'the plan resolves no Legion CLI version for the image'
mkdir -p "$directory"
state=$(jq -r '.legion_cli.state // ""' <<< "$RELEASE_PLAN")
case $state in
  reserved)
    [[ ${LEGION_CLI_BUILD:-} == success ]] ||
      fail "the build of the Legion CLI $version ended in '${LEGION_CLI_BUILD:-}', so the image has no checked assets to take"
    jq -nj --argjson sums "${LEGION_CLI_SUMS:-null}" '$sums | strings' > "$directory/SHA256SUMS"
    ;;
  skipped) jq -rj '.legion_cli.sums | strings' <<< "$RELEASE_PLAN" > "$directory/SHA256SUMS" ;;
  *) fail "the plan neither releases nor resolves the Legion CLI $version" ;;
esac
[[ -s $directory/SHA256SUMS ]] || fail "this run has no SHA256SUMS of the Legion CLI $version"
if [[ $state == skipped ]]; then
  gh release download "legion-cli-v$version" --pattern "sjawhar-legion-cli-linux-*-$version.tgz" --dir "$directory"
  for file in "$directory"/sjawhar-legion-cli-linux-*-"$version".tgz; do
    gh attestation verify "$file" --repo "${GITHUB_REPOSITORY:?}" \
      --signer-workflow "$GITHUB_REPOSITORY/.github/workflows/worker-image.yaml"
  done
fi
printf 'build-contexts=legion-cli-assets=%s\n' "$directory" >> "${GITHUB_OUTPUT:?}"
