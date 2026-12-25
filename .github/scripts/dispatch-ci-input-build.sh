#!/usr/bin/env bash
set -euo pipefail
umask 022
output=${1:?pass the output directory}
platform=${2:?pass linux-amd64 or linux-arm64}
case $(uname -m):$platform in
  x86_64:linux-amd64) bazel_row=bazel ;;
  aarch64:linux-arm64) bazel_row='bazel-aarch64' ;;
  *) echo 'Archive builder is not on the named native platform.' >&2; exit 1 ;;
esac
work=$(mktemp -d)
trap 'chmod -R u+w -- "$work"; rm -rf -- "$work"' EXIT
mkdir -- "$output"
zstd --version
source .github/scripts/ci-tools.sh
[[ $(ci_tools_field "$bazel_row" version) == "$(<.bazelversion)" ]]
ci_tools_fetch "$bazel_row" "$work/bazel"
chmod +x "$work/bazel"
bazel=("$work/bazel" "--output_base=$work/bazel-output")
# Publishing must use source assembly even when the archive consumer has a matching pin.
flags=(--config=ci --remote_cache= "--repository_cache=$work/downloads" "--repo_contents_cache=$work/contents"
  --repo_env=LEGION_BUILD_DISPATCH_CI_INPUTS=1 --repo_env=TWO_BUILDS_PREVIOUS= --repo_env=TWO_BUILDS_PREVIOUS_TAG=)

rows=$(python3 .github/scripts/dispatch-ci-input-inventory.py rows)
names=()
declare -A commits variants
while IFS=$'\t' read -r name commit variant; do
  names+=("$name")
  commits[$name]=$commit
  variants[$name]=$variant
done <<< "$rows"
[[ ${#names[@]} == 10 ]]

# Limit concurrent source assembly, not the cold-fetch benchmark or Bazel's timeout.
for ((index=0; index<${#names[@]}; index+=2)); do
  pair=("${names[@]:index:2}")
  "${bazel[@]}" fetch "${flags[@]}" --loading_phase_threads=2 "--repo=@${pair[0]}" "--repo=@${pair[1]}"
  for name in "${pair[@]}"; do
    repo=$(realpath -e -- "$work/bazel-output/external/+dispatch_release_sources+$name")
    [[ $repo == "$work/contents/"* && -s "$repo/source.tar" && -s "$repo/node_modules.tar" && -d "$repo/goproxy" ]]
    commit=$(git get-tar-commit-id < "$repo/source.tar")
    [[ $commit == "${commits[$name]}" ]]
    grep -Fxq "    commit = \"$commit\"," "$repo/BUILD.bazel"
    archive="$output/$name-$commit-$platform-${variants[$name]}.tar.zst"
    LC_ALL=C tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner \
      -cf - -C "$repo" -- source.tar node_modules.tar goproxy | zstd -qT1 -10 -o "$archive"
    bytes=$(stat -c %s -- "$archive")
    ((bytes > 0 && bytes < 2**31))
    zstd -qt -- "$archive"
    sha256sum -- "$archive"
  done
done
"${bazel[@]}" shutdown
