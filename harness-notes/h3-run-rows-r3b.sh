#!/usr/bin/env bash
# run-rows-r3b.sh SUFFIX: the rows at 34a35e2f, at the candidate's production files and at main a1e28d8b, then each tree's stored seed observations re-judged with wharness's comparator.
suffix=$1
tree=/legion/scratch/tmp/infra9352.r17/wharness
pkg=$tree/packages/pi-envoy
candidate=/legion/scratch/tmp/infra9352.r17/wfix13157/packages/pi-envoy
files="extensions/envoy.ts src/registration-state.ts src/role-topics.ts"
h3=/legion/scratch/tmp/infra9352.r17/h3
rows() {
  flock /legion/scratch/tmp/infra9352.bun.lock timeout 900 \
    bun test --timeout 50000 extensions/role-differential.test.ts > "$h3/$1" 2>&1
  echo "$1: $(grep -E '^ *[0-9]+ (pass|fail)' "$h3/$1" | tr '\n' ' ')$(grep -E '^\(fail\)' "$h3/$1" | sed -E 's/.*order ([0-9]+),.*/\1/; s/.*owed follow.s scope.*/scope-row/' | tr '\n' ' ')"
}
cd "$pkg" || exit 1
git -C "$tree" checkout -q --detach 34a35e2fdb3bed725695314e8a895c45922519b8 || exit 1
echo "harness $(sha256sum test/role-differential.ts | cut -c1-16) rows $(sha256sum extensions/role-differential.test.ts | cut -c1-16)"
rows "rows$suffix-34a3.log"
backup=$(mktemp -d)
for f in $files; do
  mkdir -p "$backup/$(dirname "$f")"
  cp "$f" "$backup/$f"
  cp "$candidate/$f" "$f"
done
echo "candidate: $(sha256sum $files | cut -c1-16 | tr '\n' ' ')"
rows "rows$suffix-head.log"
for f in $files; do
  cp "$backup/$f" "$f"
  cmp "$f" "$backup/$f" && echo "restored $f"
done
rm -r "$backup"
git -C "$tree" diff --quiet -- packages/pi-envoy/extensions/envoy.ts packages/pi-envoy/src && echo "34a35e2f production files clean"
git -C "$tree" checkout -q --detach a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7 || exit 1
rows "rows$suffix-main.log"
git -C "$tree" checkout -q --detach 34a35e2fdb3bed725695314e8a895c45922519b8
for d in r3b-head r3b-34a3 r3b-main; do
  out=$h3/rejudge/final$suffix-$d.jsonl
  rm -f "$out"
  HARNESS=$pkg/test/role-differential.ts RESULTS=$h3/$d/s1/results.jsonl,$h3/$d/s2/results.jsonl,$h3/$d/s3/results.jsonl OUT=$out \
    flock /legion/scratch/tmp/infra9352.bun.lock timeout 600 bun test --timeout 600000 "$h3/rejudge/rejudge.test.ts" > /dev/null 2>&1
  bun -e 'const rows=(await Bun.file(process.argv[1]).text()).split("\n").filter(Boolean).map(JSON.parse); for (const s of [1,2,3]) { const r=rows.filter(x=>x.seed===s); console.log(process.argv[2], "s"+s, r.length, "unexplained", r.filter(x=>x.unexplained.length).map(x=>"#"+x.index).join(" ")||"0", "| named", r.filter(x=>x.named.length).map(x=>"#"+x.index).join(" ")||"0"); }' "$out" "$d"
done
echo "wharness at $(git -C "$tree" rev-parse --short HEAD)"
