#!/usr/bin/env bash
# Read a regular file as the layers leave it, taking OCI whiteouts into account.
set -euo pipefail
tar=$1 jq=$2 layout=$3 path=$4 out=$5
relative=${path#/}
blob() { printf '%s/blobs/%s/%s\n' "$layout" "${1%%:*}" "${1#*:}"; }
fail() { printf 'oci_file: %s in %s: %s\n' "$path" "$layout" "$1" >&2; exit 1; }

manifest=$("$jq" -er 'if (.manifests | length) == 1 then .manifests[0].digest else error("not a single-platform layout") end' "$layout/index.json")
layers=$("$jq" -er '.layers[].digest' "$(blob "$manifest")")
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
found=false
while read -r layer; do
  archive=$(blob "$layer")
  listing=$("$tar" -tf "$archive")
  if awk -v path="$relative" '
    { name=$0; sub(/^\.\//, "", name); base=name; sub(/.*\//, "", base); dir=substr(name, 1, length(name)-length(base)) }
    base == ".wh..wh..opq" && (dir == "" || index(path, dir) == 1) { deleted=1 }
    base != ".wh..wh..opq" && substr(base, 1, 4) == ".wh." {
      target=dir substr(base, 5); if (path == target || index(path, target "/") == 1) deleted=1
    }
    END { exit !deleted }
  ' <<<"$listing"; then
    found=false
  fi
  member=$(awk -v path="$relative" '{ name=$0; sub(/^\.\//, "", name) } name == path { print; exit }' <<<"$listing")
  if [ -n "$member" ]; then
    rm -rf "$work/layer"
    mkdir "$work/layer"
    "$tar" -xf "$archive" -C "$work/layer" "$member"
    [ -f "$work/layer/$relative" ] && [ ! -L "$work/layer/$relative" ] || fail "layer $layer holds no regular file at $member"
    mv -f "$work/layer/$relative" "$work/result"
    found=true
  fi
done <<<"$layers"
$found || fail 'no layer leaves this file'
cp "$work/result" "$out"
