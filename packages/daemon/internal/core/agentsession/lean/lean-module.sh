#!/usr/bin/env bash
# The LakeModule action of cores.bzl's lean_module: `lake build <module>` of one module of the
# agent-session Lake project, with the Lean toolchain MODULE.bazel declares, in a project of this
# action's own: the lakefile, the source of the module and of each module it imports, and the
# build of each module it imports (the files Lake writes for it under .lake/build, which their own
# actions made). Lake finds each import built by its trace, so it builds this module alone, and
# writes its trace beside its build, so a project that holds every module's files, as a test's
# copy does, finds each one built. A module that does not build, a proof among them, and a
# `#guard_msgs in #print axioms` line that prints another axiom fail the action, which prints
# lake's log.
#
# Usage:
#   lean-module.sh --module <module> --package <the project's package> --lake <bin/lake>
#     --row <ci_tools_row.txt> --out <the output .lake/build directory> -- <project file>...
#     -- <build file of an import>...
# A project file is a path below the package (its lakefile.lean, lean-toolchain and Lean sources);
# a build file is a path below an output .lake/build directory.
set -euo pipefail

usage='usage: lean-module.sh --module <module> --package <package> --lake <lake> --row <row> --out <dir> -- <file>... -- <build file>...'
module='' package='' lake='' row='' out=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --module) module=${2:?$usage}; shift 2 ;;
    --package) package=${2:?$usage}; shift 2 ;;
    --lake) lake=${2:?$usage}; shift 2 ;;
    --row) row=${2:?$usage}; shift 2 ;;
    --out) out=${2:?$usage}; shift 2 ;;
    --) shift; break ;;
    *) echo "$usage" >&2; exit 2 ;;
  esac
done
[ -n "$module" ] && [ -n "$package" ] && [ -n "$lake" ] && [ -n "$row" ] && [ -n "$out" ] || { echo "$usage" >&2; exit 2; }

execroot=$PWD
# Lake writes the project's absolute path into the module's outputs: its trace and setup.json, and
# the .olean of a module whose elaboration records its source file. A project under mktemp's random
# name made two builds of one module differ in those bytes, so an unchanged module wrote new
# outputs to the cache. The project sits at one path per package and module instead, and a lock
# keeps two actions of the same module on one machine (where /tmp is shared, as without
# linux-sandbox's hermetic /tmp) from building in it at once.
key=$(printf '%s\n%s\n' "$package" "$module" | sha256sum | cut -c1-16)
root=/tmp/legion-lean-module
mkdir -p "$root"
exec 9>"$root/$key.lock"
flock 9
scratch=$root/$key
rm -rf "$scratch"
mkdir -p "$scratch"
trap 'rm -rf "$scratch"' EXIT
project=$scratch/project
mkdir -p "$project"
link() { # <file> <path below the project>
  mkdir -p "$project/$(dirname "$2")"
  ln -s "$execroot/$1" "$project/$2"
}
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  relative=${1#"$package"/}
  [ "$relative" != "$1" ] || { echo "lean-module.sh: $1 is not a file of $package" >&2; exit 2; }
  link "$1" "$relative"
  shift
done
[ "$#" -gt 0 ] || { echo "$usage" >&2; exit 2; }
shift
for file in "$@"; do
  relative=${file#*/.lake/build/}
  [ "$relative" != "$file" ] || { echo "lean-module.sh: $file is not below a .lake/build directory" >&2; exit 2; }
  link "$file" ".lake/build/$relative"
done

# The toolchain is the one lean-toolchain names, or this build is not the project's.
read -r _ version _ < "$row"
pin=$(< "$project/lean-toolchain")
if [ "$pin" != "leanprover/lean4:v$version" ]; then
  echo "$package/lean-toolchain names $pin, and the declared Lean toolchain is $version (.github/ci-tools.yaml's lean rows, which packages/envoy/internal/cipher/proxyrules/lean/lean-toolchain pins): move them together" >&2
  exit 1
fi

# lake finds lean beside itself. HOME is a directory of this action's own, which neither writes to
# today.
bin=$(cd "$(dirname "$lake")" && pwd)
mkdir -p "$scratch/home"
if ! (cd "$project" && HOME=$scratch/home PATH=$bin:$PATH lake build "$module" > "$scratch/lake.log" 2>&1); then
  cat "$scratch/lake.log" >&2
  echo "lake build $module failed in $package; its log is above" >&2
  exit 1
fi

path=${module//.//}
for file in lib/lean/$path.olean lib/lean/$path.olean.hash lib/lean/$path.ilean lib/lean/$path.ilean.hash \
  lib/lean/$path.trace ir/$path.c ir/$path.c.hash ir/$path.setup.json; do
  cp "$project/.lake/build/$file" "$out/$file"
done
