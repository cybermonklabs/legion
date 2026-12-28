#!/usr/bin/env bash
set -euo pipefail

scratch=/work/.tmp/parallel-clock.HqVWQ9UD
legion=/work/src/legion
archive="$scratch/rules_go-v0.65.0.zip"
registry="$scratch/source.json"
registry_patch="$scratch/module_dot_bazel_version.patch"
case_patch=patches/rules_go-case-cap.patch
memory_patch=patches/rules_go-action-memory.patch
base=ea856327684ac5c50e0f9d67d6bdae2ac6a7bf4b
parallel=bc019ab73ce858fc67250b30b0cbd2966be5196b
reexec=85f46fa500df76b82e3186704a01d96d610e911c
main=5642750f9ce7a0e3aa77277f7024b2687357fdd9
approved=3d98dc47884e082c3a0cc88e78f343c02282830d
historical_main=39ea9d3668e9c8d0b9e4feb621363d3bd65f56dc

mode=$1
run=$2
repo="$run/rules_go"
mkdir "$run" "$repo"

g() {
    env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 LC_ALL=C git -C "$repo" "$@"
}

read_patch() {
    git -C "$legion" cat-file blob "$1:$2" > "$3"
}

sri() {
    printf 'sha256-%s\n' "$(openssl dgst -sha256 -binary "$1" | openssl base64 -A)"
}

printf '%s  %s\n' 36eb4ae1387d5f910968c277de3f8d91627c7b3a321f3b3de166ea7014fd00f3 "$registry" | sha256sum --check
archive_integrity=$(sri "$archive")
registry_patch_integrity=$(sri "$registry_patch")
jq -e --arg archive "$archive_integrity" --arg patch "$registry_patch_integrity" '
    .integrity == $archive and .strip_prefix == "" and .patch_strip == 1 and
    .patches == {"module_dot_bazel_version.patch": $patch}
' "$registry"
printf 'Archive integrity: %s\nRegistry patch integrity: %s\n' "$archive_integrity" "$registry_patch_integrity"

unzip -q "$archive" -d "$repo"
g init --quiet --template=
g apply -p1 "$registry_patch"
read_patch "$main" "$memory_patch" "$run/action-memory.patch"
g apply "$run/action-memory.patch"
g add -f -A
upstream=$(g write-tree)

case_tree() {
    g read-tree --reset -u "$upstream"
    g apply --index "$1"
    g write-tree
}

read_patch "$main" "$case_patch" "$run/main.patch"
case "$mode" in
    generate)
        read_patch "$base" "$case_patch" "$run/case-base.patch"
        read_patch "$parallel" "$case_patch" "$run/parallel-input.patch"
        case_base=$(case_tree "$run/case-base.patch")
        main_tree=$(case_tree "$run/main.patch")
        parallel_tree=$(case_tree "$run/parallel-input.patch")
        test "$case_base" != "$main_tree"
        test "$case_base" != "$parallel_tree"
        printf 'Current-main source changes over case base:\n'
        g diff --name-status "$case_base" "$main_tree"
        printf 'Parallel-clock source changes over case base:\n'
        g diff --name-status "$case_base" "$parallel_tree"
        merged=$(g merge-tree --write-tree --no-messages --merge-base="$case_base" "$main_tree" "$parallel_tree")
        printf 'Merge clean: archive+prerequisites=%s case-base=%s main=%s parallel=%s merged=%s\n' \
            "$upstream" "$case_base" "$main_tree" "$parallel_tree" "$merged"
        test "$merged" != "$main_tree"
        g read-tree --reset -u "$merged"
        g add -A
        test "$(g write-tree)" = "$merged"
        g -c core.abbrev=7 diff --cached --no-color --output="$run/generated.patch" "$upstream"
        test -s "$run/generated.patch"
        g diff --cached --stat "$upstream"
        sha256sum "$run/generated.patch"
        ;;
    verify)
        first=$3
        second=$4
        read_patch "$reexec" "$case_patch" "$run/reexec.patch"
        read_patch "$historical_main" "$case_patch" "$run/historical-main.patch"
        read_patch "$approved" "$case_patch" "$run/approved.patch"
        cmp "$run/reexec.patch" "$run/main.patch"
        cmp "$run/historical-main.patch" "$run/main.patch"
        printf 'Current main, earlier main and #13380 case-cap input bytes match.\n'
        approved_tree=$(case_tree "$run/approved.patch")
        main_tree=$(case_tree "$run/main.patch")
        test "$main_tree" != "$approved_tree"
        printf 'Control: current main without the parallel clock differs from approved source:\n'
        g diff --stat "$main_tree" "$approved_tree"
        printf 'Control: the generated patch must not apply to current main with case-cap already applied.\n'
        if g apply --check "$first"; then
            printf 'Apply check unexpectedly accepted the wrong source tree.\n' >&2
            exit 1
        else
            test "$?" -eq 1
        fi
        g read-tree --reset -u "$upstream"
        cmp "$first" "$second"
        printf 'Independent patch files are byte-identical.\n'
        g apply --check "$first"
        g apply --check "$second"
        printf 'Both git apply --check commands accepted the clean pinned tree plus prerequisites.\n'
        g apply --index "$first"
        actual_tree=$(g write-tree)
        g diff --exit-code "$approved_tree" "$actual_tree"
        printf 'Full source trees identical: regenerated=%s approved=%s\n' "$actual_tree" "$approved_tree"
        g -c core.abbrev=7 diff --cached --no-color --output="$run/reapplied.patch" "$upstream"
        cmp "$first" "$run/reapplied.patch"
        printf 'Reapplying and diffing the patch yielded the original bytes.\n'
        sha256sum "$archive" "$registry" "$registry_patch" "$first" "$second"
        ;;
    *) exit 2 ;;
esac
