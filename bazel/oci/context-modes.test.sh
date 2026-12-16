#!/usr/bin/env bash
# The modes control of oci_archive (bazel/oci/BUILD.bazel, context_modes_test): the archive of
# //bazel/oci:modes_archive, built from bazel/oci/testdata/modes, must hold m/plain.txt with mode
# 0644 and m/run.sh with mode 0755, the modes git commits them with. It reads the archive's
# index.json, then the manifest it names, then that manifest's one layer, and lists the layer.
# A file of another mode fails, naming the file and both modes; a layer that lists neither file
# fails too, so a test that read nothing cannot pass.
#
# Usage: bazel/oci/context-modes.test.sh [<archive>]   (default: bazel/oci/modes.oci.tar, from the
#        runfiles root harness.sh runs it in)
set -euo pipefail

archive=${1:-bazel/oci/modes.oci.tar}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

tar -xf "$archive" -C "$work"
blob() { echo "$work/blobs/sha256/${1#sha256:}"; }
manifest=$(jq -er '.manifests | if length == 1 then .[0].digest else error("index.json names \(length) manifests") end' "$work/index.json")
layer=$(jq -er '.layers | if length == 1 then .[0].digest else error("the manifest names \(length) layers") end' "$(blob "$manifest")")
listing=$(tar -tvzf "$(blob "$layer")")
echo "context-modes: the layer $layer lists:"
echo "$listing"

failures=0
seen=0
for want in "m/plain.txt -rw-r--r-- 0644" "m/run.sh -rwxr-xr-x 0755"; do
  read -r path mode octal <<< "$want"
  line=$(awk -v path="$path" '$NF == path' <<< "$listing")
  if [ -z "$line" ]; then
    echo "context-modes: the layer lists no $path" >&2
    failures=$((failures + 1))
    continue
  fi
  seen=$((seen + 1))
  got=${line%% *}
  if [ "$got" != "$mode" ]; then
    got_octal=$(awk -v m="${got:1:9}" 'BEGIN {
      n = 0; for (i = 1; i <= 9; i++) { n = n * 2 + (substr(m, i, 1) != "-") }
      printf "%04o", n }')
    echo "context-modes: $path has mode $got_octal; want $octal" >&2
    failures=$((failures + 1))
  fi
done
if [ "$seen" -eq 0 ]; then
  echo "context-modes: read no layer entry of m/plain.txt or m/run.sh in $archive" >&2
  exit 1
fi
if [ "$failures" -gt 0 ]; then
  exit 1
fi
echo "context-modes: m/plain.txt is 0644 and m/run.sh is 0755 in the image's layer"
