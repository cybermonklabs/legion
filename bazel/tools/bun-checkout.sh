#!/usr/bin/env bash
set -euo pipefail

clear_directory_setgid() {
  python3 -c '
import sys
inp, out = sys.stdin.buffer, sys.stdout.buffer
zero = bytes(512)
while True:
    header = inp.read(512)
    if not header:
        break
    if len(header) != 512:
        sys.exit("bun-checkout.sh: a tar header is cut short")
    if header == zero:
        out.write(header)
        out.write(inp.read())
        break
    kind = header[156:157]
    if kind not in (b"0", b"\0", b"1", b"2", b"5", b"L", b"K"):
        sys.exit("bun-checkout.sh: tar entry type %r is not in the canonical form" % kind)
    field = header[124:136]
    if field[0] & 0x80:
        size = int.from_bytes(field[1:], "big")
    else:
        size = int(field.rstrip(b"\0 ").decode("ascii") or "0", 8)
    if kind == b"5":
        mode = int(header[100:108].rstrip(b"\0 ").decode("ascii"), 8)
        if mode & 0o2000:
            fixed = bytearray(header)
            fixed[100:108] = b"%07o\0" % (mode & ~0o2000)
            fixed[148:156] = b" " * 8
            fixed[148:156] = b"%06o\0 " % sum(fixed)
            header = bytes(fixed)
    out.write(header)
    left = (size + 511) // 512 * 512
    while left:
        chunk = inp.read(min(left, 1 << 16))
        if not chunk:
            sys.exit("bun-checkout.sh: a tar entry is cut short")
        out.write(chunk)
        left -= len(chunk)
'
}

canonical_archive() {
  local dir=$1
  shift
  LC_ALL=C TAR_OPTIONS= tar --sort=name --format=gnu --mtime=@0 --owner=0 --group=0 --numeric-owner \
    -cf - -C "$dir" -- "$@" | clear_directory_setgid
}

archive() {
  local dir=$1 out=$2
  shift 2
  if [ "$out" = - ]; then
    canonical_archive "$dir" "$@"
  else
    canonical_archive "$dir" "$@" > "$out"
  fi
}

layout() {
  python3 - "$@" <<'PY'
import os
import re
import sys
from collections import defaultdict

root, *members = sys.argv[1:]
HOISTED = "node_modules/.bun/node_modules"


def walk(relative):
    entries = []
    has_link = False
    with os.scandir(os.path.join(root, relative)) as children:
        for child in sorted(children, key=lambda child: child.name):
            path = f"{relative}/{child.name}"
            if child.is_symlink():
                entries.append(("link", path))
                has_link = True
            elif child.is_dir(follow_symlinks=False):
                linked, descendants = walk(path)
                entries.extend(descendants if linked else [("tree", path)])
                has_link |= linked
            elif child.is_file(follow_symlinks=False):
                entries.append(("file", path))
            else:
                sys.exit(f"bun-checkout.sh: unsupported archive entry {path}")
    return has_link, entries


def owner(path):
    package = re.match(r"node_modules/\.bun/[^/]+", path)
    if package:
        return package[0]
    holders = [member for member in members if f"{path}/".startswith(member.removesuffix("node_modules"))]
    return max(holders, key=len)


def target(link):
    return owner(os.path.normpath(os.path.join(os.path.dirname(link), os.readlink(os.path.join(root, link)))))


entries = []
for member in members:
    has_link, below = walk(member)
    entries.extend(below if has_link else [("tree", member)])

# A workspace, like a package of Bun's isolated install, links to what its manifest declares. Two
# directories declare nothing for it: the root's, whose links reach every workspace, and the one
# where Bun links every package for the programs that resolve what they do not declare.
uses = defaultdict(set)
for kind, path in entries:
    if kind == "link" and owner(path) != HOISTED:
        uses[owner(path)].add(target(path))
uses["node_modules"] = {used for used in uses["node_modules"] if used not in members}

for store in members:
    directory = store.removesuffix("node_modules")
    held, found = set(), ["node_modules", HOISTED, *(member for member in members if member.startswith(directory))]
    while found:
        name = found.pop()
        if name not in held:
            held.add(name)
            found.extend(uses[name])
    whole = store == "node_modules"
    label = os.path.dirname(store) or "."
    for member in members:
        if whole or member in held:
            print(f"{label}\tmember\t{member}")
    for kind, path in entries:
        if whole or owner(path) in held:
            print(f"{label}\t{kind}\t{path}")
PY
}

refuse() {
  echo "bun-checkout.sh: $*" >&2
  exit 2
}

publish() {
  local install=$1 root=${2:-${BUILD_WORKSPACE_DIRECTORY:-}}
  [ -n "$root" ] || refuse "publish needs ROOT, or a checkout that bazel run names in BUILD_WORKSPACE_DIRECTORY"
  if [ ! -e "$install" ]; then
    local runfiles=${RUNFILES_DIR:-}
    if [ -z "$runfiles" ]; then
      if [ -d "$0.runfiles" ]; then runfiles=$0.runfiles; else runfiles=$PWD/..; fi
    fi
    install=$runfiles/$install
  fi
  [ -f "$install" ] || refuse "no install archive at $install"
  root=$(cd "$root" && pwd -P)
  local deps
  deps=$(dirname "$(readlink -f "$install")")
  local members=()
  mapfile -t members < "$deps/members.txt"

  exec 9<"$root"
  flock 9

  local workspace member expected
  while IFS= read -r workspace; do
    [ -n "$workspace" ] || continue
    expected=false
    for member in "${members[@]}"; do
      [ "$member" != "$workspace/node_modules" ] || expected=true
    done
    if [ "$expected" = false ] &&
      { [ -e "$root/$workspace/node_modules" ] || [ -L "$root/$workspace/node_modules" ]; }; then
      refuse "undeclared dependency install at $root/$workspace/node_modules; refusing to run and leaving it untouched"
    fi
  done < "$deps/workspaces.txt"

  local missing=() existing=false
  for member in "${members[@]}"; do
    if [ ! -e "$root/$member" ] && [ ! -L "$root/$member" ]; then
      missing+=("$member")
    else
      existing=true
    fi
  done
  if [ "${#missing[@]}" -gt 0 ]; then
    staged=$(mktemp -d "$root/.bun-checkout.XXXXXX")
    trap 'rm -rf -- "$staged"' EXIT
    LC_ALL=C TAR_OPTIONS= tar -xpf "$install" -C "$staged"
    for member in "${missing[@]}"; do
      mv -T -- "$staged/$member" "$root/$member"
    done
    rm -rf -- "$staged"
    trap - EXIT
    echo "bun-checkout.sh: published ${#missing[@]} of ${#members[@]} member(s) of the declared Bun install into $root" >&2
  fi
  if [ "$existing" = true ]; then
    local actual digest
    actual=$(archive "$root" - "${members[@]}" | sha256sum)
    read -r digest < "$deps/install.sha256"
    if [ "${actual%% *}" != "$digest" ]; then
      refuse "checkout node_modules differ from the declared Bun install; refusing to run and leaving existing files untouched. Use a clean checkout or move your install aside."
    fi
    echo "bun-checkout.sh: verified the existing install in $root against install.sha256 ${digest:0:12}" >&2
  fi
  exec 9>&-
}

case "${1:-}" in
  archive)
    shift
    [ "$#" -ge 3 ] || refuse "usage: bun-checkout.sh archive DIR OUT MEMBER..."
    archive "$@"
    ;;
  layout)
    shift
    [ "$#" -ge 2 ] || refuse "usage: bun-checkout.sh layout DIR MEMBER..."
    layout "$@"
    ;;
  publish)
    shift
    [ "$#" -ge 1 ] && [ "$#" -le 2 ] || refuse "usage: bun-checkout.sh publish INSTALL [ROOT]"
    publish "$@"
    ;;
  *)
    refuse "usage: bun-checkout.sh archive DIR OUT MEMBER... | layout DIR MEMBER... | publish INSTALL [ROOT]"
    ;;
esac
