#!/usr/bin/env bash
# Tests plugins-tree.sh, the action of :plugins_tree (BUILD.bazel), over release directories and a
# claude-envoy build this test writes in the shapes of //packages/pi-envoy:release,
# //packages/pi-legion:release and //packages/claude-envoy:plugin: a directory holding one packed
# .tgz of package/ entries alone, as `bun pm pack` writes it, and the built plugin's tree, every
# file of which but one is a link to the file, as Bazel's sandbox shows an action an input tree.
#
# - The layer: every entry is root's; each tarball's files sit under /opt/legion/<plugin> with the
#   tarball's bytes and modes, its package/ prefix gone; claude-envoy's files sit under
#   /opt/legion/claude-envoy with the build's bytes and mode 0755, whatever mode the build's tree
#   gave them; every directory, the parents of each tarball's files among them, is 0755.
# - A revision of 40 hex digits is written, with a newline, to dist/build-commit of pi-envoy and of
#   claude-envoy, mode 0444, and of no other plugin; an empty revision, or the status key a build
#   with no such key leaves unexpanded, writes none.
# - Two runs over the same inputs write the same bytes.
# - Planted: a claude-envoy build without dist/envoy-channel.js, or without one role's manifest,
#   fails, naming the file; a release directory with two tarballs fails, naming the directory.
#
# Usage: plugins-tree.test.sh <bsdtar>, bsdtar as an rlocation path.
set -uo pipefail

bsdtar=$TEST_SRCDIR/$1
script=$PWD/packages/daemon/image/bun/plugins-tree.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/plugins-tree.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
umask 022
failures=0
revision=0123456789abcdef0123456789abcdef01234567

pass() { echo "ok: $1"; }
fail() {
  echo "FAIL: $1"
  failures=$((failures + 1))
}
check() {
  if [ "$2" = "$3" ]; then
    pass "$1"
  else
    fail "$1"
    printf '  want: %s\n  got:  %s\n' "$3" "$2"
  fi
}

# release <dir> <file>:<mode>...: <dir> holding one tarball of package/<file> entries, root's, of
# these modes, each file holding its own path.
release() {
  local dir=$1 spec file mode
  shift
  mkdir -p "$dir" "$work/stage/package"
  for spec in "$@"; do
    file=${spec%%:*} mode=${spec##*:}
    mkdir -p "$(dirname "$work/stage/package/$file")"
    printf '%s\n' "$file" > "$work/stage/package/$file"
    chmod "$mode" "$work/stage/package/$file"
  done
  "$bsdtar" -czf "$dir/release.tgz" --uid 0 --gid 0 -C "$work/stage" $(cd "$work/stage" && find package -type f | LC_ALL=C sort)
  rm -rf "$work/stage"
}

release "$work/pi-envoy" package.json:0644 bin/dispatch:0755 dist/envoy.js:0644
release "$work/pi-legion" package.json:0644 dist/legion.js:0644

# The claude-envoy build: its bundle, its manifest, bin/dispatch, a skill whose name holds a space
# and a hash, and the manifest of each of the six roles' three plugins, each file read-only and
# executable, as Bazel leaves every file of a tree it built.
claude=$work/claude-envoy
mkdir -p "$claude/dist" "$claude/bin" "$claude/skills/a skill#1"
printf 'channel\n' > "$claude/dist/envoy-channel.js"
printf '{}\n' > "$claude/package.json"
printf '#!/bin/sh\n' > "$claude/bin/dispatch"
printf 'skill\n' > "$claude/skills/a skill#1/SKILL.md"
for role in architect planner implementer tester reviewer merger; do
  for plugin in legion superpowers compound-engineering; do
    mkdir -p "$claude/legion/roles/$role/$plugin/.claude-plugin"
    printf '{"name":"%s"}\n' "$plugin" > "$claude/legion/roles/$role/$plugin/.claude-plugin/plugin.json"
  done
done
find "$claude" -type f -exec chmod 0555 {} +
mkdir "$work/store"
links=0
while IFS= read -r -d '' file; do
  links=$((links + 1))
  mv "$file" "$work/store/$links"
  ln -s "$work/store/$links" "$file"
done < <(find "$claude" -type f ! -name package.json -print0)

printf '%s\n' "$revision" > "$work/revision"
: > "$work/empty"
printf '{{STABLE_IMAGE_REVISION}}\n' > "$work/unexpanded"

# layer <name> <revision file> [<pi-envoy> <pi-legion> <claude-envoy>]: runs the action into
# $work/<name>.tar, its stderr in $work/<name>.stderr; returns its status.
layer() {
  bash "$script" "$bsdtar" "${3:-$work/pi-envoy}" "${4:-$work/pi-legion}" "${5:-$claude}" "$2" \
    "$work/$1.tar" 2> "$work/$1.stderr"
}

# listing <tar>: each entry's path, type, mode and owner, one a line, sorted.
listing() {
  "$bsdtar" -cf - --format=mtree --options 'mtree:!all,type,mode,uid,gid' "@$1" | grep -v '^#' | LC_ALL=C sort
}

if layer stamped "$work/revision"; then
  pass "a layer is written"
else
  fail "a layer is written: $(cat "$work/stamped.stderr")"
fi
lines=$(listing "$work/stamped.tar")

check "every entry is root's" "$(grep -cv ' gid=0 uid=0 ' <<< "$lines")" 0
check "every directory is 0755" "$(grep ' type=dir$' <<< "$lines" | grep -cv ' mode=755 ')" 0
check "pi-envoy holds the tarball's files at their modes, with dist/build-commit" \
  "$(grep '^\./opt/legion/pi-envoy' <<< "$lines")" \
  "./opt/legion/pi-envoy mode=755 gid=0 uid=0 type=dir
./opt/legion/pi-envoy/bin mode=755 gid=0 uid=0 type=dir
./opt/legion/pi-envoy/bin/dispatch mode=755 gid=0 uid=0 type=file
./opt/legion/pi-envoy/dist mode=755 gid=0 uid=0 type=dir
./opt/legion/pi-envoy/dist/build-commit mode=444 gid=0 uid=0 type=file
./opt/legion/pi-envoy/dist/envoy.js mode=644 gid=0 uid=0 type=file
./opt/legion/pi-envoy/package.json mode=644 gid=0 uid=0 type=file"
check "pi-legion holds the tarball's files at their modes, and no dist/build-commit" \
  "$(grep '^\./opt/legion/pi-legion' <<< "$lines")" \
  "./opt/legion/pi-legion mode=755 gid=0 uid=0 type=dir
./opt/legion/pi-legion/dist mode=755 gid=0 uid=0 type=dir
./opt/legion/pi-legion/dist/legion.js mode=644 gid=0 uid=0 type=file
./opt/legion/pi-legion/package.json mode=644 gid=0 uid=0 type=file"
check "the layer holds /opt, /opt/legion and the three plugins alone" \
  "$(grep -v '^\./opt/legion/\(pi-envoy\|pi-legion\|claude-envoy\)\(/\| \)' <<< "$lines")" \
  "./opt mode=755 gid=0 uid=0 type=dir
./opt/legion mode=755 gid=0 uid=0 type=dir"
check "every claude-envoy file but dist/build-commit is 0755" \
  "$(grep '^\./opt/legion/claude-envoy/.* type=file$' <<< "$lines" | grep -v ' mode=755 ')" \
  "./opt/legion/claude-envoy/dist/build-commit mode=444 gid=0 uid=0 type=file"

mkdir "$work/x"
"$bsdtar" -xpf "$work/stamped.tar" -C "$work/x"
check "each tarball's files keep their bytes" \
  "$(cat "$work/x/opt/legion/pi-envoy/bin/dispatch" "$work/x/opt/legion/pi-legion/dist/legion.js")" \
  "bin/dispatch
dist/legion.js"
check "claude-envoy's tree is the build's, file for file, with dist/build-commit" \
  "$(diff -r "$claude" "$work/x/opt/legion/claude-envoy" 2>&1)" \
  "Only in $work/x/opt/legion/claude-envoy/dist: build-commit"
check "dist/build-commit holds the revision" \
  "$(cat "$work/x/opt/legion/pi-envoy/dist/build-commit" "$work/x/opt/legion/claude-envoy/dist/build-commit")" \
  "$revision
$revision"

layer again "$work/revision"
if cmp -s "$work/stamped.tar" "$work/again.tar"; then
  pass "two runs write the same bytes"
else
  fail "two runs write the same bytes"
fi

for name in empty unexpanded; do
  if layer "$name" "$work/$name"; then
    check "a revision file holding '$(cat "$work/$name")' writes no dist/build-commit" \
      "$(listing "$work/$name.tar" | grep -c build-commit)" 0
  else
    fail "a revision file holding '$(cat "$work/$name")' writes a layer: $(cat "$work/$name.stderr")"
  fi
done

# refused <key> <case> <expected stderr> <pi-envoy> <pi-legion> <claude-envoy>: the action fails with
# that stderr.
refused() {
  local key=$1 name=$2 want=$3
  shift 3
  if layer "$key" "$work/revision" "$@"; then
    fail "$name: the action passed"
  else
    check "$name" "$(cat "$work/$key.stderr")" "$want"
  fi
}

cp -R "$claude" "$work/no-channel"
chmod -R u+w "$work/no-channel"
rm "$work/no-channel/dist/envoy-channel.js"
refused no-channel "a build without dist/envoy-channel.js fails" \
  "plugins_tree: claude-envoy's build $work/no-channel lacks dist/envoy-channel.js" \
  "$work/pi-envoy" "$work/pi-legion" "$work/no-channel"

cp -R "$claude" "$work/no-role"
chmod -R u+w "$work/no-role"
rm "$work/no-role/legion/roles/merger/compound-engineering/.claude-plugin/plugin.json"
refused no-role "a build without one role's manifest fails" \
  "plugins_tree: claude-envoy's build $work/no-role lacks legion/roles/merger/compound-engineering/.claude-plugin/plugin.json" \
  "$work/pi-envoy" "$work/pi-legion" "$work/no-role"

cp -R "$work/pi-envoy" "$work/two"
cp "$work/two/release.tgz" "$work/two/second.tgz"
refused two "a release directory with two tarballs fails" \
  "plugins_tree: $work/two holds 2 tarballs, and a release holds one" \
  "$work/two" "$work/pi-legion" "$claude"

if [ "$failures" -ne 0 ]; then
  echo "$failures case(s) failed"
  exit 1
fi
echo "all cases passed"
