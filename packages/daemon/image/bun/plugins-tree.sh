#!/usr/bin/env bash
# The action of :plugins_tree (BUILD.bazel): writes <layer>, the worker image's layer of
# /opt/legion/pi-envoy, /opt/legion/pi-legion and /opt/legion/claude-envoy, as
# packages/daemon/docker/worker.Dockerfile's plugin stage builds them.
#
# - pi-envoy and pi-legion are each release directory's one tarball, unpacked as the stage's
#   `tar xzf … --strip-components=1` unpacks it: each file with the tarball's bytes and mode, its
#   package/ prefix gone.
# - claude-envoy is the build's tree, which must hold dist/envoy-channel.js, the worker's MCP
#   server, and the manifest of each role's three plugins, as the stage checks. A tree Bazel built
#   keeps no file's mode, so each of its files is 0755, the mode tar.bzl's mtree_spec gives a file,
#   which keeps bin/dispatch runnable.
# - dist/build-commit of pi-envoy and of claude-envoy holds the first line of <revision file>,
#   mode 0444, where that line is a whole commit id; otherwise neither is written, as the runtime
#   stage writes them.
# - Every entry is root's, with time 0, and every directory is 0755.
#
# Usage: plugins-tree.sh <bsdtar> <pi-envoy release> <pi-legion release> <claude-envoy build> <revision file> <layer>
set -euo pipefail
shopt -s nullglob
umask 022
export LC_ALL=C

bsdtar=$1 pi_envoy=$2 pi_legion=$3 claude=$4 revision_file=$5 layer=$6
work=$(mktemp -d "${TMPDIR:-/tmp}/plugins-tree.XXXXXX")
trap 'rm -rf "$work"' EXIT
fail() {
  echo "plugins_tree: $1" >&2
  exit 1
}

required=(dist/envoy-channel.js)
for role in architect planner implementer tester reviewer merger; do
  for plugin in legion superpowers compound-engineering; do
    required+=("legion/roles/$role/$plugin/.claude-plugin/plugin.json")
  done
done
for path in "${required[@]}"; do
  [ -f "$claude/$path" ] || fail "claude-envoy's build $claude lacks $path"
done

# unpack <release dir> <dir>: the release's one tarball, unpacked into <dir> without its first
# path component.
unpack() {
  local tarballs=("$1"/*.tgz)
  [ "${#tarballs[@]}" -eq 1 ] || fail "$1 holds ${#tarballs[@]} tarballs, and a release holds one"
  mkdir "$2"
  "$bsdtar" -xpf "${tarballs[0]}" -C "$2" --strip-components 1
}
unpack "$pi_envoy" "$work/pi-envoy"
unpack "$pi_legion" "$work/pi-legion"

revision=
IFS= read -r revision < "$revision_file" || true
if [[ $revision =~ ^[0-9a-f]{40}$ ]]; then
  printf '%s\n' "$revision" > "$work/build-commit"
fi

# mtree reads a name, and a contents= path, with each byte outside this set written as a
# backslash and its three octal digits.
encode() {
  local text=$1 out= char i
  if [[ $text =~ ^[A-Za-z0-9._/+@%,:-]*$ ]]; then
    printf '%s' "$text"
    return
  fi
  for ((i = 0; i < ${#text}; i++)); do
    char=${text:i:1}
    if [[ $char =~ [A-Za-z0-9._/+@%,:-] ]]; then
      out+=$char
    else
      out+=$(printf '\\%03o' "'$char")
    fi
  done
  printf '%s' "$out"
}
dir_entry() {
  printf './%s type=dir uid=0 gid=0 mode=0755 time=0\n' "$(encode "$1")"
}
file_entry() {
  printf './%s type=file uid=0 gid=0 mode=%s time=0 contents=%s\n' "$(encode "$1")" "$2" "$(encode "$3")"
}
# tree_entries <path in the layer> <dir> [<mode>]: <dir> and everything under it, in the order of
# their names, each file at <mode>, or at its own mode where none is given. Links are followed:
# Bazel's sandbox shows an action each file of an input tree as a link to it.
tree_entries() {
  local to=$1 from=$2 mode=${3:-} name path
  dir_entry "$to"
  while IFS= read -r -d '' name; do
    path=$from/$name
    if [ -d "$path" ]; then
      dir_entry "$to/$name"
    elif [ -f "$path" ]; then
      file_entry "$to/$name" "${mode:-0$(stat -L -c %a "$path")}" "$path"
    else
      fail "$path is neither a file nor a directory"
    fi
  done < <(cd "$from" && find -L . -mindepth 1 -printf '%P\0' | sort -z)
}
build_commit() {
  if [ -f "$work/build-commit" ]; then
    file_entry "$1/dist/build-commit" 0444 "$work/build-commit"
  fi
}

{
  echo '#mtree'
  dir_entry opt
  dir_entry opt/legion
  tree_entries opt/legion/pi-envoy "$work/pi-envoy"
  build_commit opt/legion/pi-envoy
  tree_entries opt/legion/pi-legion "$work/pi-legion"
  tree_entries opt/legion/claude-envoy "$claude" 0755
  build_commit opt/legion/claude-envoy
} > "$work/spec"
"$bsdtar" -cf "$layer" --format=gnutar "@$work/spec"
