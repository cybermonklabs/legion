<<<<<<< conflict 1 of 1
%%%%%%% diff from: puwmnqku a1394b1a "ci: keep per-run values and unread files out of test cache keys (#9456)"
\\\\\\\        to: pzyxmrsk 4f778736 "Merge main a1394b1a into legion/LINUX-3461 (LINUX-3461)"
+#!/usr/bin/env bash
+# The action twin of runner.sh, for a bun_build target (bazel/bun/defs.bzl): copies the files the
+# target declares into a directory of its own, links the install's node_modules into it as
+# runner.sh does, and runs one command there that writes the target's one output.
+#
+# Usage (the macro writes it):
+#   build.sh <bun> <@bun_deps package.json> <directory> <output> <file...> -- <command...>
+# The directory is the one, from the root, the command runs in. Each @OUT@ in the command becomes
+# the output's absolute path. A command whose first word is `bun` runs the pinned Bun.
+set -euo pipefail
+bun=$(readlink -f "$1")
+deps_manifest=$2
+directory=$3
+out="$PWD/$4"
+shift 4
+ws=$(mktemp -d "${TMPDIR:-/tmp}/bun-build.XXXXXX")
+trap 'rm -rf -- "$ws"' EXIT
+while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
+  mkdir -p "$ws/$(dirname "$1")"
+  cp -L "$1" "$ws/$1"
+  shift
+done
+[ "$#" -gt 1 ] || { echo "build.sh: no command after --" >&2; exit 2; }
+shift
+
+# The install's node_modules (bazel/bun/repositories.bzl), linked as runner.sh links it.
+deps=$(dirname "$(readlink -f "$deps_manifest")")
+mkdir -p "$ws/node_modules"
+ln -s "$deps/node_modules/.bun" "$ws/node_modules/.bun"
+for entry in "$deps"/node_modules/* "$deps"/node_modules/.[!.]*; do
+  [ -e "$entry" ] || [ -L "$entry" ] || continue
+  [ "$(basename "$entry")" = .bun ] && continue
+  cp -a "$entry" "$ws/node_modules/"
+done
+while IFS= read -r workspace; do
+  [ -d "$deps/$workspace/node_modules" ] || continue
+  mkdir -p "$ws/$workspace"
+  cp -a "$deps/$workspace/node_modules" "$ws/$workspace/"
+done < "$deps/workspaces.txt"
+
+export HOME="$ws/.home" BUN_INSTALL_CACHE_DIR="$ws/.bun-cache" DO_NOT_TRACK=1 NO_COLOR=1
+mkdir -p "$HOME" "$ws/.bin"
+ln -s "$bun" "$ws/.bin/bun"
+export PATH="$ws/.bin:$PATH"
+command=("$@")
+[ "${command[0]}" = bun ] && command[0]=$bun
+command=("${command[@]//@OUT@/$out}")
+cd "$ws/$directory"
+"${command[@]}"
+++++++ xnqukkmk b595a87a "ci(dispatch-browser): build the web app and binaries in Bazel, so one tree keys one browser result (#9454)"
#!/usr/bin/env bash
# The action of bun_build (bazel/bun/defs.bzl): runs a package script in a copy of the files the
# target declares and copies the directory the script writes into the target's output directory.
#
# Usage (the rule writes it):
#   build.sh <bun> <bun-checkout.sh> <install.tar> <directory> <script> <out_dir> <output> <files>
# <bun> is the pinned Bun; <bun-checkout.sh> and <install.tar> the declared install's publisher
# and archive (@bun_checkout//:install, with its install.sha256, members.txt and workspaces.txt);
# <directory> the one, from the root, the script runs in; <out_dir> the directory, from
# <directory>, the script writes; <output> the declared directory it goes to; <files> a file
# listing every declared input, one path from the execution root a line.
#
# The script runs on the Bun runtime (`bun --bun run`), and `node` on PATH is the same Bun, as in
# the image build of the web app (packages/envoy/docker/Dockerfile builds it in the oven/bun image,
# whose `node` is a link to bun): a Node from the host would be an input no key holds.
#
# The install is published inside the copy: a bundler resolves each module to its real path and
# writes that path, relative to the root, into the build (Vite's source maps), so an install
# outside the copy would put this machine's output base in the bytes.
set -euo pipefail

bun=$(readlink -f "$1")
publisher=$2
install=$3
directory=$4
script=$5
out_dir=$6
output=$PWD/$7
files=$8

work=$(mktemp -d "$PWD/bun-build.XXXXXX")
# A package can ship a directory without its write bit, which rm needs to empty it.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp" "$work/bin"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -

bash "$publisher" publish "$install" "$ws"

for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
export PATH="$work/bin:$PATH"
export HOME=$work/home
export TMPDIR=$work/tmp
export BUN_INSTALL_CACHE_DIR=$work/bun-cache
export DO_NOT_TRACK=1
export NO_COLOR=1

(cd "$ws/$directory" && "$bun" --bun run "$script")
[ -d "$ws/$directory/$out_dir" ] || {
  echo "build.sh: bun run $script wrote no $directory/$out_dir" >&2
  exit 1
}
mkdir -p "$output"
cp -R "$ws/$directory/$out_dir/." "$output/"
>>>>>>> conflict 1 of 1 ends
