#!/bin/sh
# Every ELF the package layer (//packages/daemon/image/apt:debs) adds resolves each library it
# needs. The loader finds them through /etc/ld.so.cache, which dpkg's ldconfig trigger writes and
# rules_distroless never runs, so the image carries the cache as one of the install scripts'
# captured effects (packages/daemon/image/postinst); this is what shows that cache serves the
# layer. As root, so a file only root can read is read too. /probe/files/debs-paths lists the
# layer's paths; ldd names each library it cannot find, and a file that is no dynamic ELF of this
# machine, which ldd refuses, needs none.
set -eu
scratch="$(mktemp -d)"
elfs=0 unresolved=0
while IFS= read -r path; do
  if [ ! -f "$path" ] || [ -L "$path" ]; then
    continue
  fi
  magic="$(od -An -N4 -tx1 "$path" | tr -d ' \n')"
  [ "$magic" = 7f454c46 ] || continue
  elfs=$((elfs + 1))
  ldd "$path" > "$scratch/ldd" 2>&1 || continue
  sed -n 's/^[[:space:]]*\([^[:space:]]*\) => not found$/\1/p' "$scratch/ldd" > "$scratch/missing"
  while IFS= read -r library; do
    echo "ldd: $path needs $library, which no directory the loader searches holds" >&2
    unresolved=$((unresolved + 1))
  done < "$scratch/missing"
done < /probe/files/debs-paths
rm -rf "$scratch"
echo "ldd: $elfs ELF files of the package layer; $unresolved libraries unresolved"
[ "$elfs" -gt 0 ]
[ "$unresolved" = 0 ]
