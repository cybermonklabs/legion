#!/bin/sh
set -eu

pin=$1
arch=$2
out=$3
tools=${4:-bazel/tools/tools.MODULE.bazel}
IFS=' ' read -r version arm64 extra < "$pin"
case "$arch" in
    amd64)
        platform=linux-x64
        integrity=$(awk -F '"' -v version="$version" '
            /^[[:space:]]*name = "codex_linux_amd64",$/ { codex = 1 }
            codex && /^[[:space:]]*integrity = [{]/ {
                for (i = 2; i + 2 <= NF; i += 4)
                    if ($i == version && $(i + 1) ~ /^:[[:space:]]*$/) print $(i + 2)
            }
            codex && /^[)]$/ { exit }
        ' "$tools")
        ;;
    arm64) platform=linux-arm64; integrity=$arm64 ;;
    *) printf 'Codex has no worker build for %s\n' "$arch" >&2; exit 1 ;;
esac
if [ -n "$extra" ] || ! printf '%s\n' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' ||
    ! printf '%s\n' "$integrity" | grep -Eq '^sha512-[A-Za-z0-9+/]{86}==$'; then
    printf 'Invalid Codex version or %s integrity in the repository tool pins\n' "$platform" >&2
    exit 1
fi

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
archive=$scratch/codex.tgz
url=https://registry.npmjs.org/@openai/codex/-/codex-${version}-${platform}.tgz
permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)'
# shellcheck source=.github/scripts/ci-retry.sh
. "$(dirname -- "$0")/../../../.github/scripts/ci-retry.sh"
retry 310 "Codex download" curl -fsSL --max-time 300 -o "$archive" "$url"
openssl dgst -sha512 -binary -out "$scratch/digest" "$archive"
actual=$(openssl base64 -A -in "$scratch/digest")
if [ "sha512-$actual" != "$integrity" ]; then
    printf 'Codex archive integrity mismatch for %s\n' "$url" >&2
    exit 1
fi

tar -xzf "$archive" -C "$scratch" --no-same-owner
set -- "$scratch"/package/vendor/*
if [ "$#" -ne 1 ] || [ ! -x "$1/bin/codex" ]; then
    printf 'Codex %s package has no unique executable\n' "$version" >&2
    exit 1
fi
mkdir -p "$out"
cp -R "$1/." "$out/"
install -m 0644 /usr/share/common-licenses/Apache-2.0 "$out/LICENSE"
if [ -f "$scratch/package/NOTICE" ]; then
    install -m 0644 "$scratch/package/NOTICE" "$out/NOTICE"
fi
chmod -R go-w "$out"
printf '%s\n' "$version" > "$out/version"
printf 'Installed Codex %s for %s\n' "$version" "$platform"
