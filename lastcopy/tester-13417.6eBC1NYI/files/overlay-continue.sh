#!/usr/bin/env bash
set -euo pipefail
root=/work/.tmp/tester-13417.6eBC1NYI/overlay
old="$root/3d98dc47884e082c3a0cc88e78f343c02282830d"
new="$root/459594208370b26f5612a66b392cef2b341a69d7"
g() { env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git "$@"; }
g diff --no-index --exit-code "$root/approved" "$root/exact"
count=0
apply=0
while IFS= read -r path; do
    cmp "$old/$path" "$new/$path"
    if [[ $path == patches/rules_go-tool-gc-goopts.patch ]]; then apply=1; fi
    if [[ $apply == 1 ]]; then
        flags=()
        if [[ $path == patches/rules_go-tool-gc-goopts.patch ]]; then flags+=(--unidiff-zero); fi
        for side in approved exact; do
            g -C "$root/$side" apply --check "${flags[@]}" "$new/$path"
            g -C "$root/$side" apply "${flags[@]}" "$new/$path"
        done
        printf 'Applied to both: %s (%s)\n' "$path" "${flags[*]:-strict git apply}"
    fi
    ((count+=1))
done < "$new/rules-go-patches"
test "$count" -eq 12
printf 'Compared all %s additional patch inputs in order.\n' "$count"
g diff --no-index --exit-code "$root/approved" "$root/exact"
printf 'Complete overlaid source trees match.\n'
