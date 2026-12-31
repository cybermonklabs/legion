#!/usr/bin/env bash
set -euo pipefail

[[ $# -eq 2 ]] || { echo 'usage: release-check-packed-legion-cli.sh <plugin> <packed tarball>' >&2; exit 2; }
plugin=$1 tarball=$2
root=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
list=$root/.github/legion-cli.json
expect=${RUNNER_TEMP:?}/legion-cli-carry/$plugin
fail() { echo "::error::$plugin: $*" >&2; exit 1; }

names=$(jq -r --arg plugin "$plugin" '.binaries | to_entries[] | select(.value.plugins | index($plugin)) | .key' "$list")
manifest=$(tar -xzOf "$tarball" package/package.json)
members=$(tar -tzf "$tarball")
launcher=$root/packages/legion-cli/launcher.js
unpacked=$(mktemp -d)
trap 'rm -rf "$unpacked"' EXIT
tar -xzf "$tarball" -C "$unpacked"
launcher_size=$(wc -c < "$launcher" | tr -d ' ')
copies=$(find "$unpacked" -type f -size "${launcher_size}c")
while IFS= read -r file; do
  if [[ -z $file ]] || ! cmp -s "$file" "$launcher"; then continue; fi
  member=${file#"$unpacked"/}
  name=${member#package/bin/}
  if [[ $member != "package/bin/$name" ]] || ! grep -qxF -- "$name" <<< "$names"; then
    fail "the packed tarball holds packages/legion-cli/launcher.js at $member, which .github/legion-cli.json does not name for it"
  fi
done <<< "$copies"
if [[ -z $names ]]; then
  if grep -qxF package/bin/legion-cli.json <<< "$members" ||
    jq -e '.optionalDependencies // {} | keys | any(startswith("@sjawhar/legion-cli-"))' <<< "$manifest" >/dev/null; then
    fail "the packed tarball carries the Legion CLI, which .github/legion-cli.json does not name for it"
  fi
  exit 0
fi
[[ -f $expect/version ]] || fail "the release list names it, but the carry step did not run"
version=$(<"$expect/version")
[[ -n $version ]] || fail "the release list names it, but the plan resolves no Legion CLI version"
[[ -f $expect/bin-type ]] || fail "the carry step did not record the package's bin"
bin_type=$(<"$expect/bin-type")
stamp=$(tar -xzOf "$tarball" package/bin/legion-cli.json) || fail "the packed tarball holds no bin/legion-cli.json"
repository=https://github.com/${GITHUB_REPOSITORY:-cybermonklabs/legion}
while IFS= read -r os_arch; do
  os=${os_arch%/*} arch=${os_arch#*/}
  platform=$os-${arch/amd64/x64}
  archive=legion-cli-$os-$arch.tar.gz
  sha=$(awk -v name="$archive" '$2 == name || $2 == "*" name { print $1 }' "$expect/SHA256SUMS")
  [[ $sha =~ ^[0-9a-f]{64}$ ]] || fail "SHA256SUMS of the Legion CLI $version has no checksum for $archive"
  jq -e --arg v "$version" --arg p "$platform" --arg sha "$sha" \
    --arg url "$repository/releases/download/legion-cli-v$version/$archive" \
    '.version == $v and .assets[$p] == {url: $url, sha256: $sha}' <<< "$stamp" >/dev/null ||
    fail "bin/legion-cli.json does not name $archive of the Legion CLI $version with its checksum"
  pin=@sjawhar/legion-cli-$platform
  jq -e --arg v "$version" --arg pin "$pin" '.optionalDependencies[$pin] == $v' <<< "$manifest" >/dev/null ||
    fail "package.json does not pin $pin at $version"
done < <(jq -r '.targets | keys[]' "$list")
held=$(jq -r --arg plugin "$plugin" '[.binaries[] | select(.plugins | index($plugin)) | .floating != true] | any' "$list")
jq -e --argjson held "$held" '(.publishConfig.tag // "latest") == (if $held then "held" else "latest" end)' <<< "$manifest" >/dev/null ||
  fail "package.json asks for the wrong npm dist-tag (held is $held)"
while IFS= read -r name; do
  listing=$(tar -tvzf "$tarball" "package/bin/$name") || fail "the packed tarball holds no bin/$name"
  [[ $listing == "-rwxr-xr-x "* ]] || fail "bin/$name is not a regular file with mode 0755"
  tar -xzOf "$tarball" "package/bin/$name" | cmp -s - "$root/packages/legion-cli/launcher.js" ||
    fail "bin/$name is not packages/legion-cli/launcher.js"
  if [[ $bin_type == object ]]; then
    jq -e --arg name "$name" '(.bin | type) == "object" and .bin[$name] == "bin/" + $name' <<< "$manifest" >/dev/null ||
      fail "package.json does not name bin/$name as its $name bin"
  fi
done <<< "$names"
echo "$plugin carries the Legion CLI $version: $(paste -sd ' ' <<< "$names")"
