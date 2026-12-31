#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."
root=$(pwd -P)
fixtures="$root/.github/scripts/testdata/legion-cli"
check="$root/.github/scripts/release-legion-cli-ship-check.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
mkdir -p .github archives github/legion-cli/bin npm/package/bin

case "$(uname -sm)" in
  'Linux x86_64') os=linux; arch=amd64; cpu=x64 ;;
  'Linux aarch64'|'Linux arm64') os=linux; arch=arm64; cpu=arm64 ;;
  'Darwin x86_64') os=darwin; arch=amd64; cpu=x64 ;;
  'Darwin arm64') os=darwin; arch=arm64; cpu=arm64 ;;
  *) echo 'Unsupported test host' >&2; exit 1 ;;
esac
version=1.2.3
github_tar="legion-cli-$os-$arch.tar.gz"
npm_tar="sjawhar-legion-cli-$os-$cpu-$version.tgz"
manifest=npm/package/package.json
cp "$fixtures/two.json" .github/legion-cli.json
jq -n --arg name "@sjawhar/legion-cli-$os-$cpu" --arg version "$version" --arg os "$os" --arg cpu "$cpu" \
  '{name: $name, version: $version, os: [$os], cpu: [$cpu]}' > "$manifest"
for name in alpha beta; do
  cat > "github/legion-cli/bin/$name" <<'SH'
#!/bin/sh
case "$1" in
  --version) printf '%s 1.2.3\n' "${0##*/}" ;;
  --help) exit 0 ;;
  *) exit 2 ;;
esac
SH
  chmod 755 "github/legion-cli/bin/$name"
  cp -p "github/legion-cli/bin/$name" "npm/package/bin/$name"
done

checksum=(sha256sum)
if ! command -v sha256sum >/dev/null; then
  checksum=(shasum -a 256)
fi
pack() {
  tar -czf "archives/$github_tar" -C github legion-cli
  tar -czf "archives/$npm_tar" -C npm package
  (cd archives && "${checksum[@]}" "$github_tar" "$npm_tar" > SHA256SUMS)
}

expect_rejection() {
  local name=$1 expected=$2 output
  if output=$(bash "$check" archives "$version" 2>&1); then
    printf 'FAIL %s: ship check accepted a bad asset set\n%s\n' "$name" "$output" >&2
    exit 1
  fi
  if [[ $output != *"$expected"* ]]; then
    printf 'FAIL %s: expected %s in output\n%s\n' "$name" "$expected" "$output" >&2
    exit 1
  fi
  printf 'PASS %s\n' "$name"
}

pack
bash "$check" archives "$version" || { echo 'FAIL good host assets' >&2; exit 1; }
echo 'PASS two binaries in good host assets'

printf '#' >> npm/package/bin/beta
pack
expect_rejection 'one changed byte in the npm copy, with current checksums' 'copies differ'
cp -p github/legion-cli/bin/beta npm/package/bin/beta

for path in github/legion-cli/bin/beta npm/package/bin/beta; do
  printf '#!/bin/sh\nprintf "beta 9.9.9\\n"\n' > "$path"
done
pack
expect_rejection 'both copies print the wrong version' 'version output'

for path in github/legion-cli/bin/beta npm/package/bin/beta; do
  printf '#!/bin/sh\nprintf "beta 1.2.3\\n\\n"\n' > "$path"
done
pack
expect_rejection 'both copies print an extra version line' 'version output'

for path in github/legion-cli/bin/beta npm/package/bin/beta; do
  cat > "$path" <<'SH'
#!/bin/sh
case "$1" in
  --version) printf 'beta 1.2.3\n' ;;
  *) exit 2 ;;
esac
SH
done
pack
expect_rejection 'both copies fail --help' '--help failed'
cp -p github/legion-cli/bin/alpha github/legion-cli/bin/beta
cp -p github/legion-cli/bin/beta npm/package/bin/beta

chmod 644 npm/package/bin/beta
pack
expect_rejection 'npm binary mode loses execute permissions' 'executable file'
rm npm/package/bin/beta
pack
expect_rejection 'the second npm binary is missing' 'bin/beta'
cp -p github/legion-cli/bin/beta npm/package/bin/beta

jq '.cpu = ["invalid"]' "$manifest" > "$work/manifest"
mv "$manifest" "$work/good-manifest"
mv "$work/manifest" "$manifest"
pack
expect_rejection 'wrong npm package metadata' 'package.json'
mv "$work/good-manifest" "$manifest"

pack
printf '0%.0s' {1..64} > archives/SHA256SUMS
printf '  %s\n' "$github_tar" >> archives/SHA256SUMS
(cd archives && "${checksum[@]}" "$npm_tar" >> SHA256SUMS)
expect_rejection 'a bad checksum' 'SHA256SUMS'

pack
printf 'unlisted asset\n' > archives/other.tgz
expect_rejection 'an asset with no checksum entry' 'SHA256SUMS'
rm archives/other.tgz

pack
mv "archives/$github_tar" "$work/$github_tar"
(cd archives && "${checksum[@]}" "$npm_tar" > SHA256SUMS)
expect_rejection 'a missing archive for the host' "$github_tar"
mv "$work/$github_tar" "archives/$github_tar"
pack

jq --arg target "$os/$arch" 'del(.targets[$target])' "$fixtures/two.json" > .github/legion-cli.json
expect_rejection 'the host target is not in the map' "$os/$arch"
jq '.binaries = {}' "$fixtures/two.json" > .github/legion-cli.json
expect_rejection 'the list is empty' 'no binaries'

jq 'del(.binaries.beta)' "$fixtures/two.json" > .github/legion-cli.json
rm github/legion-cli/bin/beta npm/package/bin/beta
pack
bash "$check" archives "$version" || { echo 'FAIL one binary' >&2; exit 1; }
echo 'PASS one binary in good host assets'
