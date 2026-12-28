#!/usr/bin/env bash
set -euo pipefail
root=/work/.tmp/cap-stack.X6LKC1GY
variant=$1
case_patch=$2
plant=${3:-}
base=39ea9d3668e9c8d0b9e4feb621363d3bd65f56dc
p=$(mktemp -d "$root/$variant.XXXXXXXX")
archive=$root/rules_go-v0.65.0.zip
printf '%s  %s\n' d4a6e93dc63944172bc3b915a11bfa8d7391c9f1fdc11d7e43724f497617f0e5 "$archive" | sha256sum --check -
unzip -q "$archive" -d "$p"
(cd "$p" && git -C /work/src/legion show "$base:patches/rules_go-action-memory.patch" | git apply --check -)
(cd "$p" && git -C /work/src/legion show "$base:patches/rules_go-action-memory.patch" | git apply -)
(cd "$p" && git apply --check "$case_patch" && git apply "$case_patch")
case "$plant" in
  '') ;;
  parallel) (cd "$p" && git apply /work/infra9347/reviews/rev13417-3d98dc47/plant-13417.diff);;
  frame-unset) patch -F0 "$p/go/tools/bzltestutil/casecap.go" /work/infra9347/reviews/rev13417-3d98dc47/plant-13380-unset.diff;;
  frame-end) patch -F0 "$p/go/tools/bzltestutil/casecap.go" /work/infra9347/reviews/rev13417-3d98dc47/plant-13380-noop-end.diff;;
  /*) (cd "$p" && git apply "$plant");;
  *) exit 2;;
esac
printf '%s\n' "$p" | tee "$root/$variant.directory"
