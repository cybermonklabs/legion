#!/usr/bin/env bash
# omp_home's action (omp_home.bzl): writes <layer>, a gzip layer of what Oh My Pi's first run in the
# image leaves under /home/legion, and <cpu>, the processor that run had.
#
# - <omp> links the CodeGraph plugin of <plugins>, the Oh My Pi plugins' install, into the legion
#   profile (`omp plugin link`), which also extracts Oh My Pi's native module on this first run; then
#   `omp config list` makes the profile's agent/agent.db, which the image's final probe requires.
#   Both run with HOME at the layer's home and nothing else of the action's environment.
# - Oh My Pi extracts only the variant of its native module that the processor selects, and the
#   image ships the AVX2 one, pi_natives.linux-x64-modern.node: any other variant, or more than one
#   module, fails the action, naming what it found and the processor.
# - The link and the plugins' lock name the plugin where the image holds it,
#   /opt/omp-plugins/node_modules/@bopstack/pi-codegraph; a file or link that still names the
#   action's scratch directory fails the action. The profile's logs are left out.
# - Every entry is the runtime user's, 1000:1000, at one fixed time, in name order. The layer holds
#   no entry for /home/legion itself, whose mode and owner are the home layer's.
#
# Usage: omp-home.sh <bsdtar> <omp> <plugins install.tar> <layer> <cpu>
set -euo pipefail
umask 022

bsdtar=$1 omp=$2 plugins=$3 layer=$4 cpu=$5
work=$(mktemp -d "${TMPDIR:-/tmp}/omp-home.XXXXXX")
trap 'rm -rf "$work"' EXIT
work=$(cd "$work" && pwd -P)
fail() {
  echo "omp_home: $1" >&2
  exit 1
}
absolute() {
  case $1 in
    /*) printf '%s\n' "$1" ;;
    *) printf '%s\n' "$PWD/$1" ;;
  esac
}
bsdtar=$(absolute "$bsdtar")
omp=$(absolute "$omp")
plugins=$(absolute "$plugins")
layer=$(absolute "$layer")
cpu=$(absolute "$cpu")

plugin=node_modules/@bopstack/pi-codegraph
shipped=/opt/omp-plugins/$plugin
home=$work/root/home/legion
mkdir -p "$work/plugins" "$home" "$work/tmp"
"$bsdtar" -xf "$plugins" -C "$work/plugins"
[ -f "$work/plugins/$plugin/package.json" ] || fail "$plugins holds no $plugin/package.json"

model=$(sed -n '/^model name[[:space:]]*:/{s/^model name[[:space:]]*: *//p;q}' /proc/cpuinfo)
flags=$(sed -n '/^flags[[:space:]]*:/{s/^flags[[:space:]]*://p;q}' /proc/cpuinfo)
case " $flags " in
  *" avx2 "*) avx2=yes ;;
  *) avx2=no ;;
esac
processor="model name '${model:-none}', avx2 $avx2"

# run_omp <args>...: Oh My Pi in the layer's home, from a working directory that holds no project.
run_omp() {
  if ! (cd "$work/tmp" && env -i PATH=/usr/bin:/bin HOME="$home" OMP_PROFILE=legion LANG=C.UTF-8 \
    TMPDIR="$work/tmp" "$omp" "$@") > "$work/omp.out" 2>&1; then
    cat "$work/omp.out" >&2
    fail "omp $* failed"
  fi
}
run_omp plugin link "$work/plugins/$plugin"
run_omp config list

natives=()
if [ -d "$home/.omp/natives" ]; then
  while IFS= read -r -d '' file; do
    natives+=("${file#"$home"/}")
  done < <(find "$home/.omp/natives" -type f -print0 | LC_ALL=C sort -z)
fi
if [ "${#natives[@]}" != 1 ] || [ "${natives[0]##*/}" != pi_natives.linux-x64-modern.node ]; then
  fail "Oh My Pi extracted ${natives[*]:-no native module} on a processor of $processor; the image ships the AVX2 variant, pi_natives.linux-x64-modern.node, alone"
fi
printf 'model name: %s\navx2: %s\nnatives: %s\n' "${model:-none}" "$avx2" "${natives[0]}" > "$cpu"

link=$home/.omp/profiles/legion/plugins/$plugin
lock=$home/.omp/profiles/legion/plugins/omp-plugins.lock.json
[ -L "$link" ] || fail "omp plugin link left no link at ${link#"$work/root"}"
[ -f "$lock" ] || fail "omp plugin link left no ${lock#"$work/root"}"
ln -sfn "$shipped" "$link"
sed -i "s|$work/plugins/$plugin|$shipped|g" "$lock"
rm -rf "$home/.omp/profiles/legion/logs"
held=$({
  grep -rlF "$work" "$home" || true
  find "$home" -type l -lname "$work/*"
} | LC_ALL=C sort -u)
[ -z "$held" ] || fail "these still name the action's scratch directory $work: ${held//$'\n'/, }"

find "$home" -exec touch -h -d @946684800 {} +
cd "$work/root"
find ./home/legion -mindepth 1 | LC_ALL=C sort > "$work/entries"
"$bsdtar" -cf "$layer" --format=gnutar --uid 1000 --gid 1000 --numeric-owner -n -T "$work/entries" \
  --gzip --options 'gzip:!timestamp'
