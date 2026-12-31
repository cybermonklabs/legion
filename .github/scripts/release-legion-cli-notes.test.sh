#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."
root=$(pwd -P)
notes="$root/.github/scripts/release-legion-cli-notes.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
mkdir .github
cp "$root/.github/scripts/testdata/legion-cli/two.json" .github/legion-cli.json

pack() {
  local dir=$1 target=$2
  shift 2
  rm -rf "$dir"
  mkdir -p "$dir/legion-cli/bin"
  for name in "$@"; do printf '#!/bin/sh\n' > "$dir/legion-cli/bin/$name"; done
  printf 'notices\n' > "$dir/legion-cli/THIRD_PARTY_NOTICES"
  tar -czf "assets/legion-cli-$target.tar.gz" -C "$dir" legion-cli
}

fresh() {
  rm -rf assets
  mkdir assets
  for target in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do pack "src-$target" "$target" alpha beta; done
  printf 'not an archive the notes read\n' > assets/sjawhar-legion-cli-linux-x64-1.2.3.tgz
}

expect_rejection() {
  local name=$1 expected=$2 output
  if output=$(bash "$notes" assets 2>&1); then
    printf 'FAIL %s: the notes were written\n%s\n' "$name" "$output" >&2
    exit 1
  fi
  if [[ $output != *"$expected"* ]]; then
    printf 'FAIL %s: expected %s in the output\n%s\n' "$name" "$expected" "$output" >&2
    exit 1
  fi
  printf 'PASS %s\n' "$name"
}

fresh
output=$(bash "$notes" assets)
expected=$'### Binaries\n\nEach archive of this release holds these programs:\n\n- `alpha`\n- `beta`'
if [[ $output != "$expected" ]]; then
  printf 'FAIL the listed binaries: got\n%s\n' "$output" >&2
  exit 1
fi
echo 'PASS the notes name each binary the archives ship'

pack src-darwin-arm64 darwin-arm64 alpha
expect_rejection 'an archive without a listed binary' 'legion-cli-darwin-arm64.tar.gz ships alpha'

fresh
pack src-linux-amd64 linux-amd64 alpha beta envoy-send
expect_rejection 'an archive with an unlisted binary' 'legion-cli-linux-amd64.tar.gz ships alpha beta envoy-send'

fresh
jq 'del(.binaries.beta)' .github/legion-cli.json > list.json && mv list.json .github/legion-cli.json
expect_rejection 'a list without a shipped binary' 'and .github/legion-cli.json lists alpha'
cp "$root/.github/scripts/testdata/legion-cli/two.json" .github/legion-cli.json

fresh
rm assets/legion-cli-linux-arm64.tar.gz
expect_rejection 'a missing archive' 'holds 3 of the 4 archives'

rm -rf assets
mkdir assets
expect_rejection 'no archive' 'holds 0 of the 4 archives'

jq '.binaries = {}' "$root/.github/scripts/testdata/legion-cli/two.json" > .github/legion-cli.json
fresh
expect_rejection 'an empty list' 'lists no binary'
