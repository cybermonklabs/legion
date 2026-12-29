#!/usr/bin/env bash
set -euo pipefail

input=${1:?usage: archive.sh <dist-input export> <output-dir> <release-version>}
out=${2:?output directory required}
version=${3:?release version required}
: "${GITHUB_SHA:?the source commit is required}" "${GITHUB_REPOSITORY:?the source repository is required}"

pkg=bazel/images/legion-dist
inventory=$(mktemp)
trap 'rm -f -- "$inventory"' EXIT
cat "$input/plugin-inventory" "$input/omp-inventory" "$input/codex-inventory" "$input/direct-inventory" > "$inventory"
# Only the files and links are required. The unpacker creates their parent directories.
(
  cd "$input/rootfs"
  find . ! -type d -print0 | LC_ALL=C sort -z |
    tar --null --no-recursion --hard-dereference --format=gnu --mtime=@0 \
      --owner=0 --group=0 --numeric-owner --mode=go-w,a-s -cf - -T - | gzip -n
) > "$pkg/release-payload.tar.gz"
printf '%s\n' \
  "org.opencontainers.image.source=https://github.com/$GITHUB_REPOSITORY" \
  "org.opencontainers.image.revision=$GITHUB_SHA" \
  "org.opencontainers.image.version=$version" > "$pkg/release-labels.txt"
cp "$input/release-env" "$pkg/release-env.txt"

bazel build --config=ci "//$pkg:index"
layout="$(bazel info --config=ci execution_root)/$(bazel cquery --config=ci --output=files "//$pkg:index")"
# skopeo creates children after applying the directory mode from the archive.
tar -C "$layout" --dereference --mode=u+w -cf "$out/dist.oci.tar" .
python3 -B "$pkg/inventory.py" "$out/dist.oci.tar" "$inventory" "$out/dist-files.txt"
