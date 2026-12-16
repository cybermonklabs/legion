#!/usr/bin/env bash
# The declared Bun install, @bun_checkout: the one form of its archive, and its one publisher.
#
#   bun-checkout.sh archive DIR OUT MEMBER...
#     Writes the trees MEMBER... of DIR to OUT ("-" for stdout) in the canonical form. The
#     repository rule (repositories.bzl) makes install.tar with it, and publish verifies an
#     existing install with it, so the two cannot drift.
#
#   bun-checkout.sh publish INSTALL [ROOT]
#     Publishes @bun_checkout's INSTALL (its install.tar, beside members.txt, workspaces.txt and
#     install.sha256) into the checkout ROOT. ROOT defaults to the checkout `bazel run` was called
#     from, and INSTALL may be a runfiles path, so a workflow step publishes with
#       bazel run //bazel/tools:publish_bun_checkout
#     and with-tools.sh calls the same function before it runs a test that declares bun_checkout.
#     Under one lock per checkout it refuses a workspace node_modules that no member declares,
#     moves into place only the members that are missing (it never replaces one), and, where any
#     member was already there, re-archives every member in the canonical form and refuses a
#     digest other than install.sha256. It exits 2 on a refusal and leaves every member that
#     existed before it ran untouched; members it filled before such a refusal stay in place. The
#     lock writes nothing, so a test in linux-sandbox, which mounts the checkout read-only unless
#     it lies under the client's TMPDIR, verifies an install published before it; where this
#     process may not write beside the checkout, a missing member is refused, naming the command
#     above.
set -euo pipefail

# GNU tar records a directory's setgid bit, which a directory inherits from the volume it sits on:
# a group-owned build volume sets it on every new directory, a CI runner's checkout does not. This
# filter clears that one bit on directory headers and changes nothing else, so every file mode,
# executable bits included, stays as tar recorded it, and an altered mode is still refused. It
# fails on an entry type the canonical form does not hold.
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

# The canonical form, on stdout.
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

  # Serialize publication and verification per checkout: an exclusive flock(2) on the checkout's
  # own directory, opened for reading. flock needs no write access, so a publisher that may not
  # write the checkout takes it too (linux-sandbox mounts a checkout read-only unless it lies under
  # the client's TMPDIR), and every publisher of the checkout, inside a sandbox or outside it,
  # locks the same directory. The staging directory sits beside the checkout, so no walk of its
  # sources reads it.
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
    if [ ! -w "$root/.." ]; then
      refuse "the declared Bun install lacks ${missing[*]} in $root, and this process may not write beside the checkout (linux-sandbox mounts a checkout read-only unless it lies under the client's TMPDIR); publish the install first: bazel run //bazel/tools:publish_bun_checkout"
    fi
    # Not local: the EXIT trap runs after this function's locals are gone.
    staged=$(mktemp -d "$root/../.bun-checkout.XXXXXX")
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
    # A marker cannot prove an existing install's contents. Re-archive every declared tree in the
    # canonical form, extra entries, links, modes and bytes included; a stale or modified install
    # is never executed.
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
  publish)
    shift
    [ "$#" -ge 1 ] && [ "$#" -le 2 ] || refuse "usage: bun-checkout.sh publish INSTALL [ROOT]"
    publish "$@"
    ;;
  *)
    refuse "usage: bun-checkout.sh archive DIR OUT MEMBER... | publish INSTALL [ROOT]"
    ;;
esac
