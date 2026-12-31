#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."
root=$(pwd -P)
fixtures="$root/.github/scripts/testdata/legion-cli"
build="$root/.github/scripts/release-build-legion-cli.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/repo/.github" "$work/repo/scripts"
cp .bun-version LICENSE "$work/repo"
for fixture in first:alpha second:beta; do
  module="$work/repo/packages/${fixture%:*}"
  package="$module/cmd/${fixture#*:}"
  mkdir -p "$package"
  printf 'module example.com/%s\n\ngo 1.22\n' "${fixture%:*}" > "$module/go.mod"
  cp "$fixtures/main.go.txt" "$package/main.go"
done
cat > "$work/repo/scripts/go-third-party-notices.sh" <<'SH'
#!/bin/sh
set -eu
out=$1
shift
printf '%s %s %s/%s %s\n' "${PWD##*/}" "$CGO_ENABLED" "$GOOS" "$GOARCH" "$*" > "$out"
SH
chmod +x "$work/repo/scripts/go-third-party-notices.sh"
export GITHUB_REPOSITORY=example/legion
mkdir "$work/bin"
cp -p "$fixtures/go" "$work/bin"
export PATH="$work/bin:$PATH"
cd "$work/repo"

fail() { echo "FAIL: $*" >&2; exit 1; }

list_files() {
  (cd "$1" && find . -type f | LC_ALL=C sort)
}

check_manifest() {
  jq -e --arg name "@sjawhar/legion-cli-$1-$2" --arg version "$3" --arg os "$1" --arg cpu "$2" \
    --argjson names "$4" '
    .name == $name and .version == $version and .os == [$os] and .cpu == [$cpu] and
    .license == "Apache-2.0" and .repository == {type: "git", url: "https://github.com/example/legion"} and
    .files == ["bin", "THIRD_PARTY_NOTICES"] and (has("bin") or has("scripts") | not) and
    (.description as $description | all($names[]; . as $binary | $description | contains($binary)))
  ' "$5" > /dev/null || fail "unexpected package.json in $5"
}

jq '.binaries = {}' "$fixtures/two.json" > .github/legion-cli.json
status=0
bash "$build" --version 1.2.3 --out empty > "$work/empty.log" 2>&1 || status=$?
if [[ $status != 2 || -e empty ]] || ! grep -Fq 'no binaries' "$work/empty.log"; then
  cat "$work/empty.log" >&2
  fail "empty list should exit 2, explain why, and write nothing (exit $status)"
fi
echo 'PASS empty list'

cp "$fixtures/two.json" .github/legion-cli.json
bash "$build" --version 1.2.3 --out 'out with space'
asset_dir='out with space/assets'
expected_assets=(
  legion-cli-darwin-amd64.tar.gz legion-cli-darwin-arm64.tar.gz legion-cli-linux-amd64.tar.gz legion-cli-linux-arm64.tar.gz
  sjawhar-legion-cli-darwin-arm64-1.2.3.tgz sjawhar-legion-cli-darwin-x64-1.2.3.tgz
  sjawhar-legion-cli-linux-arm64-1.2.3.tgz sjawhar-legion-cli-linux-x64-1.2.3.tgz
)
[[ $(list_files "$asset_dir") == "$(printf './%s\n' SHA256SUMS "${expected_assets[@]}")" ]] || fail 'default asset names'
(cd "$asset_dir" && sha256sum "${expected_assets[@]}" | cmp - SHA256SUMS) || fail 'SHA256SUMS names and digests'

for platform in darwin/amd64/x64 darwin/arm64/arm64 linux/amd64/x64 linux/arm64/arm64; do
  os=${platform%%/*}
  arch=${platform#*/}
  arch=${arch%/*}
  cpu=${platform##*/}
  package="out with space/npm/legion-cli-$os-$cpu"
  github_tar="$asset_dir/legion-cli-$os-$arch.tar.gz"
  npm_tar="$asset_dir/sjawhar-legion-cli-$os-$cpu-1.2.3.tgz"
  [[ $(list_files "$package") == $'./LICENSE\n./README.md\n./THIRD_PARTY_NOTICES\n./bin/alpha\n./bin/beta\n./package.json' ]] || fail "package layout for $platform"
  [[ $(tar -tzf "$github_tar") == $'legion-cli/\nlegion-cli/THIRD_PARTY_NOTICES\nlegion-cli/bin/\nlegion-cli/bin/alpha\nlegion-cli/bin/beta' ]] || fail "GitHub archive layout for $platform"
  [[ $(tar -tzf "$npm_tar" | LC_ALL=C sort) == $'package/LICENSE\npackage/README.md\npackage/THIRD_PARTY_NOTICES\npackage/bin/alpha\npackage/bin/beta\npackage/package.json' ]] || fail "npm archive layout for $platform"
  mkdir -p "$work/extract/$os/$arch"
  extracted="$work/extract/$os/$arch"
  tar -xpzf "$github_tar" -C "$extracted"
  tar -xpzf "$npm_tar" -C "$extracted"
  check_manifest "$os" "$cpu" 1.2.3 '["alpha","beta"]' "$extracted/package/package.json"
  cmp LICENSE "$extracted/package/LICENSE"
  printf 'first 0 %s/%s ./cmd/alpha\nsecond 0 %s/%s ./cmd/beta\n' "$os" "$arch" "$os" "$arch" > "$work/expected-notices"
  cmp "$work/expected-notices" "$extracted/legion-cli/THIRD_PARTY_NOTICES"
  cmp "$work/expected-notices" "$extracted/package/THIRD_PARTY_NOTICES"
  for name in alpha beta; do
    for dir in "$package" "$extracted/legion-cli" "$extracted/package"; do
      [[ $(stat -c %a "$dir/bin/$name") == 755 ]] || fail "binary mode for $dir/bin/$name"
      cmp "$package/bin/$name" "$dir/bin/$name"
    done
    module=first
    [[ $name != beta ]] || module=second
    [[ $(< "$package/bin/$name") == "0 $os/$arch $module ./cmd/$name -X main.version=1.2.3" ]] || fail "wrong Go build inputs for $platform $name"
  done
done
echo 'PASS four targets, asset layout, modes, checksums, manifest, stamps, and notices'

bash "$build" --version 1.2.3 --out second --target linux/amd64
cmp "$asset_dir/legion-cli-linux-amd64.tar.gz" second/assets/legion-cli-linux-amd64.tar.gz
cmp "$asset_dir/sjawhar-legion-cli-linux-x64-1.2.3.tgz" second/assets/sjawhar-legion-cli-linux-x64-1.2.3.tgz
echo 'PASS repeated packing produces identical archives'

jq 'del(.binaries.beta)' "$fixtures/two.json" > .github/legion-cli.json
bash "$build" --version '' --out dev --target linux/amd64 --target darwin/arm64 --no-notices
[[ $(list_files dev/assets) == $'./SHA256SUMS\n./legion-cli-darwin-arm64.tar.gz\n./legion-cli-linux-amd64.tar.gz\n./sjawhar-legion-cli-darwin-arm64-0.0.0-dev.tgz\n./sjawhar-legion-cli-linux-x64-0.0.0-dev.tgz' ]] || fail 'explicit targets and dev archive names'
[[ $(tar -tzf dev/assets/legion-cli-linux-amd64.tar.gz) == $'legion-cli/\nlegion-cli/bin/\nlegion-cli/bin/alpha' ]] || fail '--no-notices GitHub archive layout'
[[ $(tar -tzf dev/assets/sjawhar-legion-cli-linux-x64-0.0.0-dev.tgz | LC_ALL=C sort) == $'package/LICENSE\npackage/README.md\npackage/bin/alpha\npackage/package.json' ]] || fail '--no-notices npm archive layout'
check_manifest linux x64 0.0.0-dev '["alpha"]' dev/npm/legion-cli-linux-x64/package.json
echo 'PASS explicit targets, --no-notices, and the unstamped dev package'

bash "$build" --version '' --out unpacked --target linux/amd64 --no-pack
host_package=unpacked/npm/legion-cli-linux-x64
[[ $(< "$host_package/bin/alpha") == '0 linux/amd64 first ./cmd/alpha ' ]] || fail 'empty version should omit the stamp'
[[ ! -e unpacked/assets ]] || fail '--no-pack wrote assets'
[[ $(list_files "$host_package") == $'./LICENSE\n./README.md\n./THIRD_PARTY_NOTICES\n./bin/alpha\n./package.json' ]] || fail '--no-pack package layout'
echo 'PASS --no-pack retains the package directory and its notices'

status=0
bash "$build" --version 1.2.3 --out invalid --target linux/amd64 --target plan9/amd64 > "$work/invalid.log" 2>&1 || status=$?
if [[ $status != 2 || -e invalid ]] || ! grep -Fq 'plan9/amd64' "$work/invalid.log"; then
  cat "$work/invalid.log" >&2
  fail 'unlisted target should exit 2 and write nothing'
fi
echo 'PASS unlisted target'

for field in image floating; do
  jq --arg field "$field" '.binaries.alpha |= del(.[$field])' "$fixtures/two.json" > .github/legion-cli.json
  status=0
  bash "$build" --version 1.2.3 --out malformed --target linux/amd64 > "$work/malformed.log" 2>&1 || status=$?
  if [[ $status != 2 || -e malformed ]] || ! grep -Fq 'alpha needs a package, a stamp, a plugins list, and image and floating booleans' "$work/malformed.log"; then
    cat "$work/malformed.log" >&2
    fail "a binary without a $field boolean should exit 2 and write nothing"
  fi
done
echo 'PASS malformed binary entry'
