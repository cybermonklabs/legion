#!/usr/bin/env bash
# run-three.sh SUFFIX: run-all3.sh at 34a35e2f, main a1e28d8b and 9fa77274 in turn, then return wharness to 34a35e2f.
suffix=$1
tree=/legion/scratch/tmp/infra9352.r17/wharness
for pair in "34a35e2fdb3bed725695314e8a895c45922519b8 r3-34a3" "a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7 r3-main" "9fa77274b39054508b02f5432ed91d433884de53 r3-9fa7"; do
  set -- $pair
  git -C "$tree" checkout -q --detach "$1" || exit 1
  rm -rf "/legion/scratch/tmp/infra9352.r17/h3/$2$suffix"
  echo "== $2$suffix $(git -C "$tree" rev-parse --short HEAD)"
  /legion/scratch/tmp/infra9352.r17/h3/run-all3.sh "$tree" "$2$suffix"
done
git -C "$tree" checkout -q --detach 34a35e2fdb3bed725695314e8a895c45922519b8
