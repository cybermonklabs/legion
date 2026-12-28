#!/usr/bin/env bash
set -euo pipefail
root=/work/.tmp/tester-13417.6eBC1NYI
legion=/work/src/legion-wt/cap-stack-13417-sparse-X6LKC1GY
old=3d98dc47884e082c3a0cc88e78f343c02282830d
new=459594208370b26f5612a66b392cef2b341a69d7
mkdir "$root/overlay"
for rev in "$old" "$new"; do
    base="$root/overlay/$rev"
    mkdir "$base"
    git -C "$legion" archive "$rev" MODULE.bazel patches bazel/patches | tar -x -C "$base"
    python3 "$root/patch-order.py" "$base/MODULE.bazel" > "$base/rules-go-patches"
    test -s "$base/rules-go-patches"
    cat "$base/rules-go-patches"
done
cmp "$root/overlay/$old/rules-go-patches" "$root/overlay/$new/rules-go-patches"
old_overlay="$root/overlay/$old"
new_overlay="$root/overlay/$new"
count=0
for side in approved exact; do
    cp -a "$root/$side" "$root/overlay/$side"
done
while IFS= read -r path; do
    [[ $path == bazel/* || $path == patches/* ]]
    cmp "$old_overlay/$path" "$new_overlay/$path"
    for side in approved exact; do
        (cd "$root/overlay/$side" && env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git apply --check "$new_overlay/$path" && env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git apply "$new_overlay/$path")
    done
    ((count+=1))
done < "$new_overlay/rules-go-patches"
if [[ $count == 0 ]]; then printf 'UNKNOWN: no downstream patches checked\n'; exit 1; fi
printf 'Checked and applied %s additional exact-head overrides in both source trees.\n' "$count"
exec git diff --no-index --exit-code "$root/overlay/approved" "$root/overlay/exact"
