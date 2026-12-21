#!/usr/bin/env bash
# base_file's action (bazel/image/defs.bzl): writes <out>, the file at <path> in the image of the
# OCI layout <layout>, as its layers leave it. The layers are read in the manifest's order, and
# each layer's whiteouts (`.wh.<name>`, and `.wh..wh..opq` for a whole directory) remove what the
# layers below it hold before its own entries count, as a container runtime applies them. It fails,
# naming the path, when no layer leaves it, when it is no regular file, and when the layout holds
# other than one image manifest.
#
# Usage: base-file.sh <bsdtar> <jq> <layout> <path> <out>
set -euo pipefail

bsdtar=$1 jq=$2 layout=$3 path=$4 out=$5
rel=${path#/}
fail() {
  echo "base_file: $path of $layout: $1" >&2
  exit 1
}
blob() { printf '%s/blobs/%s/%s' "$layout" "${1%%:*}" "${1#*:}"; }

count=$("$jq" -r '.manifests | length' "$layout/index.json")
[ "$count" = 1 ] || fail "its index.json lists $count manifests, and base_file reads the one image of a platform"
manifest=$(blob "$("$jq" -r '.manifests[0].digest' "$layout/index.json")")
"$jq" -e '.layers | type == "array"' "$manifest" >/dev/null ||
  fail "its manifest holds no list of layers: an image index, where base_file reads one platform's image"

work=$(mktemp -d "${TMPDIR:-/tmp}/base-file.XXXXXX")
trap 'rm -rf "$work"' EXIT
found=""
while read -r layer; do
  tar=$(blob "$layer")
  listing=$("$bsdtar" -tf "$tar")
  # A whiteout in this layer of the path or of a directory above it, or an opaque marker in a
  # directory above it, removes what the layers below left there.
  if awk -v rel="$rel" '
    {
      name = $0
      sub(/^\.?\//, "", name)
      sub(/\/$/, "", name)
      base = name
      sub(/.*\//, "", base)
      dir = substr(name, 1, length(name) - length(base))
      if (base == ".wh..wh..opq") {
        if (dir == "" || index(rel, dir) == 1) hit = 1
      } else if (substr(base, 1, 4) == ".wh.") {
        target = dir substr(base, 5)
        if (rel == target || index(rel, target "/") == 1) hit = 1
      }
    }
    END { exit !hit }
  ' <<<"$listing"; then
    found=""
  fi
  member=$(awk -v rel="$rel" '{ name = $0; sub(/^\.?\//, "", name) } name == rel { print; exit }' <<<"$listing")
  if [ -n "$member" ]; then
    rm -rf "$work/layer"
    mkdir "$work/layer"
    "$bsdtar" -xf "$tar" -C "$work/layer" "$member" || fail "layer $layer holds it as $member, which bsdtar could not extract alone"
    [ -f "$work/layer/$rel" ] && [ ! -L "$work/layer/$rel" ] || fail "layer $layer holds it as no regular file"
    mv "$work/layer/$rel" "$work/found"
    found=$layer
  fi
done < <("$jq" -r '.layers[].digest' "$manifest")

[ -n "$found" ] || fail "no layer of the image leaves it"
cp "$work/found" "$out"
