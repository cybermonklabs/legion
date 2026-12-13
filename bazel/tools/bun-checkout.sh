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
#     existed before it ran untouched; members it filled before such a refusal stay in place.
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
  LC_ALL=C TAR_OPTIONS='' tar --sort=name --format=gnu --mtime=@0 --owner=0 --group=0 --numeric-owner \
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

# Entry hashes locate install drift without printing private payload or link targets.
diagnose_archive_difference() {
  python3 -c '
import hashlib
import json
import sys
import tarfile

remaining = 256 * 1024 * 1024

class DiagnosticLimit(Exception):
    pass

def describe(archive, entry):
    global remaining
    if entry is None:
        return None
    kinds = {b"0": "file", b"\0": "file", b"1": "hardlink", b"2": "symlink", b"5": "directory"}
    value = {"path": entry.name[:256], "type": kinds.get(entry.type, entry.type.hex()),
             "mode": oct(entry.mode), "size": entry.size}
    if len(entry.name) > 256:
        value["path_sha256"] = hashlib.sha256(entry.name.encode("utf-8", "surrogateescape")).hexdigest()
    if entry.isfile():
        if entry.size > remaining:
            raise DiagnosticLimit()
        remaining -= entry.size
        digest = hashlib.sha256()
        with archive.extractfile(entry) as payload:
            while True:
                chunk = payload.read(65536)
                if not chunk:
                    break
                digest.update(chunk)
        value["sha256"] = digest.hexdigest()
    elif entry.islnk() or entry.issym():
        value["link_sha256"] = hashlib.sha256(entry.linkname.encode("utf-8", "surrogateescape")).hexdigest()
    return value

try:
    with tarfile.open(sys.argv[1], mode="r|") as expected, tarfile.open(fileobj=sys.stdin.buffer, mode="r|") as actual:
        for _ in range(65536):
            left, right = expected.next(), actual.next()
            if left is None and right is None:
                print("bun-checkout.sh: archive difference is outside the bounded entry diagnostics")
                break
            pair = {"expected": describe(expected, left), "actual": describe(actual, right)}
            if pair["expected"] != pair["actual"]:
                print("bun-checkout.sh: first difference " + json.dumps(pair, ensure_ascii=True, separators=(",", ":")))
                break
            expected.members.clear()
            actual.members.clear()
        else:
            raise DiagnosticLimit()
except DiagnosticLimit:
    print("bun-checkout.sh: first-difference diagnostic limit reached (65536 member pairs, 256 MiB payload)")
except (OSError, tarfile.TarError, ValueError) as error:
    print("bun-checkout.sh: first-difference diagnostic unavailable (" + type(error).__name__ + ")")
finally:
    # Finish the producer stream so a found difference does not turn GNU tar into a broken pipe.
    while sys.stdin.buffer.read(65536):
        pass
' "$1"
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

  # Serialize publication and verification per checkout. The lock and the staging directory sit
  # beside the checkout, so no walk of its sources reads them.
  local lock
  lock=$(printf '%s' "$root" | sha256sum)
  exec 9>"$root/../.bun-checkout-${lock%% *}.lock"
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
    local staged
    staged=$(mktemp -d "$root/../.bun-checkout.XXXXXX")
    trap 'rm -rf -- "$staged"' EXIT
    LC_ALL=C TAR_OPTIONS='' tar -xpf "$install" -C "$staged"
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
      if ! archive "$root" - "${members[@]}" | diagnose_archive_difference "$install" >&2; then
        echo "bun-checkout.sh: first-difference diagnostic failed; the archive mismatch is still refused" >&2
      fi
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
