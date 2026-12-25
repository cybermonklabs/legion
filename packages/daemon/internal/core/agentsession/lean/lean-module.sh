#!/usr/bin/env bash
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
link() {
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

read -r _ version _ < "$row"
pin=$(< "$project/lean-toolchain")
if [ "$pin" != "leanprover/lean4:v$version" ]; then
  echo "$package/lean-toolchain names $pin, and the declared Lean toolchain is $version (.github/ci-tools.yaml's lean rows, which packages/envoy/internal/cipher/proxyrules/lean/lean-toolchain pins): move them together" >&2
  exit 1
fi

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
