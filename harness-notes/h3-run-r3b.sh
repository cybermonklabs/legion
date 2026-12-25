#!/usr/bin/env bash
# run-r3b.sh: rows and seeds 1-3 with the candidate's production files on 34a35e2f, then at 34a35e2f, then at main a1e28d8b; restores wharness.
tree=/legion/scratch/tmp/infra9352.r17/wharness
candidate=/legion/scratch/tmp/infra9352.r17/wfix13157/packages/pi-envoy
files="extensions/envoy.ts src/registration-state.ts src/role-topics.ts"
h3=/legion/scratch/tmp/infra9352.r17/h3
git -C "$tree" checkout -q --detach 34a35e2fdb3bed725695314e8a895c45922519b8 || exit 1
backup=$(mktemp -d)
for f in $files; do
  mkdir -p "$backup/$(dirname "$f")"
  cp "$tree/packages/pi-envoy/$f" "$backup/$f"
  cp "$candidate/$f" "$tree/packages/pi-envoy/$f"
done
echo "== r3b-head: $(cd "$tree/packages/pi-envoy" && sha256sum $files | cut -c1-16 | tr '\n' ' ')"
rm -rf "$h3/r3b-head"
"$h3/run-all3.sh" "$tree" r3b-head
for f in $files; do
  cp "$backup/$f" "$tree/packages/pi-envoy/$f"
  cmp "$tree/packages/pi-envoy/$f" "$backup/$f" && echo "restored $f"
done
rm -r "$backup"
git -C "$tree" diff --quiet -- packages/pi-envoy/extensions/envoy.ts packages/pi-envoy/src && echo "34a35e2f production files clean"
echo "== r3b-34a3"
rm -rf "$h3/r3b-34a3"
"$h3/run-all3.sh" "$tree" r3b-34a3
git -C "$tree" checkout -q --detach a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7 || exit 1
echo "== r3b-main"
rm -rf "$h3/r3b-main"
"$h3/run-all3.sh" "$tree" r3b-main
git -C "$tree" checkout -q --detach 34a35e2fdb3bed725695314e8a895c45922519b8
echo "wharness at $(git -C "$tree" rev-parse --short HEAD)"
