#!/usr/bin/env bash
# Builds a counter plugin from its pinned source and loads it into the pinned qemu-user once:
# insnwin (insnwin.c), the windows a test counts in its own process, and insnproc (insnproc.c), the
# instructions of each process of a server that runs under the counter. The //bazel/qemu:insnwin
# and //bazel/qemu:insnproc genrules run it, and so does a remote test's pod, which runs the
# checkout's own copy as the test user (theorem-labs/agent-infra#13936). Each legion commit thus
# carries the steps that build its counter, and the Bazel build and the pod refuse the same things: a
# source its pin below does not name, a qemu-user that links a library neither its tree nor the
# host holds, a compiler warning, and a plugin that qemu-user does not load, whose
# QEMU_PLUGIN_VERSION it does not support.
#
# Usage: build-insnwin.sh --source <insnwin.c|insnproc.c> --header <qemu-plugin.h> --qemu-root <dir>
#                         --cc <compiler> --out <plugin.so> [--wrapper <path>]
#                         [-- <compiler flag>...]
#   --qemu-root  the unpacked qemu-user packages of this machine's architecture: <dir>/usr/bin holds
#                qemu-<guest>, and <dir>/usr/lib/<triplet> the libraries it links
#   --wrapper    also writes there the program that runs that qemu-user with those libraries: a
#                pod's LEGION_TEST_QEMU (Bazel's is the qemu repository's own wrapper, bazel/deb)
# Each refusal exits 1 with a line that names it; a success prints one line, with qemu-user's
# version.
set -euo pipefail

# The SHA-256 of each plugin's source: the plugin is the source its pin names, and a change to the
# source changes the pin with it.
INSNWIN_SHA256=5e842d0e90a6664a5a48687ee0d7b06c73ea90a9fff328da308a8914b2de7d54
INSNPROC_SHA256=eb670677aa6c73cbe09fac9a989e8c20f7d97aa2f42ec18c5c3d3cb8446936c8

die() {
  echo "build-insnwin: $*" >&2
  exit 1
}

source='' header='' root='' cc='' out='' wrapper=''
while (($#)); do
  case $1 in
    --source | --header | --qemu-root | --cc | --out | --wrapper)
      (($# >= 2)) || die "$1 needs a value"
      case $1 in
        --source) source=$2 ;;
        --header) header=$2 ;;
        --qemu-root) root=$2 ;;
        --cc) cc=$2 ;;
        --out) out=$2 ;;
        --wrapper) wrapper=$2 ;;
      esac
      shift 2
      ;;
    --)
      shift
      break
      ;;
    *) die "unknown argument $1" ;;
  esac
done
[[ -n $source && -n $header && -n $root && -n $cc && -n $out ]] ||
  die "usage: build-insnwin.sh --source <insnwin.c|insnproc.c> --header <qemu-plugin.h> --qemu-root <dir> --cc <compiler> --out <plugin.so> [--wrapper <path>] [-- <compiler flag>...]"

# The plugin the source is, its pin, and the argument its load check gives it: insnproc writes its
# counts to the file it is given.
case $(basename "$source") in
  insnwin.c) plugin=insnwin pin=$INSNWIN_SHA256 ;;
  insnproc.c) plugin=insnproc pin=$INSNPROC_SHA256 ;;
  *) die "$source is neither insnwin.c nor insnproc.c, the two sources this script pins" ;;
esac

case "$(uname -m)" in
  x86_64) guest=x86_64 triplet=x86_64-linux-gnu ;;
  aarch64 | arm64) guest=aarch64 triplet=aarch64-linux-gnu ;;
  *) die "no qemu-user guest for this machine's architecture, $(uname -m)" ;;
esac

echo "$pin  $source" | sha256sum --check --quiet - >/dev/null 2>&1 ||
  die "$source is not the source its pin names ($pin): change the pin with the source"

# qemu-user runs the plugin and the wrapper runs qemu-user from any directory, so both take absolute
# paths.
root=$(cd "$root" && pwd) || die "the qemu tree $root is not a directory"
absolute() { case $1 in /*) echo "$1" ;; *) echo "$PWD/$1" ;; esac }
out=$(absolute "$out")
qemu=$root/usr/bin/qemu-$guest
libs=$root/usr/lib/$triplet
[[ -x $qemu ]] || die "the qemu tree $root holds no usr/bin/qemu-$guest"

linked=$(LD_LIBRARY_PATH=$libs ldd "$qemu" 2>&1) || die "ldd cannot read qemu-$guest's libraries: $linked"
missing=$(grep '=> not found' <<<"$linked" | tr -s ' \t\n' ' ') || true
[[ -z $missing ]] || die "qemu-$guest links a library neither $libs nor the host holds:$missing"

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
run=${wrapper:-$scratch/qemu}
run=$(absolute "$run")
if ! printf "#!/bin/sh\nLD_LIBRARY_PATH='%s'\nexport LD_LIBRARY_PATH\nexec '%s' \"\$@\"\n" "$libs" "$qemu" >"$run" ||
  ! chmod 0755 "$run"; then
  die "cannot write the qemu-user wrapper $run"
fi

"$cc" "$@" -O2 -Wall -Werror -shared -fPIC -I"$(dirname "$header")" -o "$out" "$source" ||
  die "$cc did not build the plugin from $source"

# The load check runs through the wrapper, so a pod's LEGION_TEST_QEMU is checked with the plugin it
# is given beside. -U keeps the wrapper's LD_LIBRARY_PATH out of the guest. qemu-user writes a
# refusal to its stderr and the plugin's lines to the -D log, so the message quotes both.
log=$scratch/load.log
load=$out
[[ $plugin == insnproc ]] && load=$out,counts=$scratch/load.counts
if ! "$run" -U LD_LIBRARY_PATH -cpu max -plugin "$load" -d plugin -D "$log" /bin/true 2>"$scratch/load.err" ||
  ! grep -qx "$plugin: installed" "$log"; then
  die "qemu-$guest does not load the $plugin plugin built against $header: $(tail -q -n 3 "$scratch/load.err" "$log" 2>/dev/null | tr '\n' ' ')"
fi
version=$("$run" -version) || die "qemu-$guest -version failed"
echo "build-insnwin: ${version%%$'\n'*}, the $plugin plugin $out from $source (sha256 $pin)"
