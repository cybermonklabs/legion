#!/usr/bin/env bash
# install-noble-packages.sh <zsh|tmux>: the runner's zsh or tmux when it runs, else Ubuntu 24.04's
# (noble's) packages of it, fetched from Ubuntu's pool at the paths pinned below and installed
# with dpkg. It reads no apt index and runs no apt-get.
#
# It returns at once when `zsh --version` or `tmux -V` succeeds. Else it reads the architecture
# with `dpkg --print-architecture` (amd64 from archive.ubuntu.com/ubuntu, arm64 from
# ports.ubuntu.com/ubuntu-ports), fetches each package pinned for that tool and architecture
# through ci-tools.sh's ci_tools_curl, holds each to its pin with `sha256sum --check --strict`, and
# refuses before dpkg runs on any difference. Then `dpkg -G -i` installs them all, through sudo
# unless it runs as root: -G keeps a newer copy of a library the runner already holds.
#
# Each zsh package's fetch is capped at 22 s, as #6900 capped it: claude-envoy's 12-minute budget
# gives its zsh step 60 s (INFRA-7846's decision D1). Each tmux package's fetch takes
# ci_tools_curl's whole ladder (120 s of new attempts, 10 s per attempt). The steps that use the
# two actions take limits sized from those bounds (`.github/scripts/step-limits.py#install-noble-packages.sh`).
#
# Each pin is its package's SHA256 in Ubuntu's noble index (dists/noble/main/binary-<arch>/Packages.gz),
# which dists/noble/InRelease signs: check that signature and that index's digest before a pin
# changes. Tests reach a local pool through ci-tools.sh's CI_TOOLS_URL_BASE seam.
#
# Run: .github/scripts/install-noble-packages.sh zsh
# CI runs it through .github/actions/install-zsh and .github/actions/install-tmux.
set -euo pipefail

tool=${1:-}
case $tool in
  zsh) probe=(zsh --version) cap=22 ;;
  tmux) probe=(tmux -V) cap='' ;;
  *)
    echo "::error::install-noble-packages.sh takes zsh or tmux, not '$tool'" >&2
    exit 2
    ;;
esac
if version=$("${probe[@]}" 2>/dev/null); then
  printf "Using the runner's %s: %s\n" "$tool" "$version"
  exit 0
fi

arch=$(dpkg --print-architecture)
case $arch in
  amd64) mirror=https://archive.ubuntu.com/ubuntu ;;
  arm64) mirror=https://ports.ubuntu.com/ubuntu-ports ;;
  *)
    echo "::error::install-noble-packages.sh pins no $tool packages for $arch, only for amd64 and arm64" >&2
    exit 1
    ;;
esac

names=() digests=() paths=()
while read -r name digest path; do
  case $path in *_"$arch".deb | *_all.deb) ;; *) continue ;; esac
  [ "$name" = "$tool" ] || continue
  names+=("${path##*/}") digests+=("$digest") paths+=("$path")
done <<'PINS'
zsh 56d160585b417af0cc04d7372f74a3b734609d7cc43ef8ea6e92bfdfc27f77c3 pool/main/z/zsh/zsh-common_5.9-6ubuntu2_all.deb
zsh bd5cc8dd3a01a6db38c0a815d75202c356a9c7f378674ba7bed9bc86dcba8af0 pool/main/z/zsh/zsh_5.9-6ubuntu2_amd64.deb
zsh 3793dc77fa48800593cbef52339c6b3259faa845b0c2220bd64ea84861e548f6 pool/main/z/zsh/zsh_5.9-6ubuntu2_arm64.deb
tmux 3da51e864e4067779a2ba3a87daf5e4d8030c0aaa6291a1ce12483d4f73bf752 pool/main/libe/libevent/libevent-core-2.1-7t64_2.1.12-stable-9ubuntu2_amd64.deb
tmux 46c0dfbfeca19ba0773398d654b7e7225b178f26b414f0e2f8250519551bfb32 pool/main/libu/libutempter/libutempter0_1.2.1-3build1_amd64.deb
tmux 8a62bd2fbe4e17bad9585c4428d95e275a0850b65bafcee599d672e5f11df5bb pool/main/t/tmux/tmux_3.4-1build1_amd64.deb
tmux 5d850f798f640405b3209639d65e1daa9dc2441338d0c3130c2cd40c7650ec44 pool/main/libe/libevent/libevent-core-2.1-7t64_2.1.12-stable-9ubuntu2_arm64.deb
tmux ba9c2f6b051d47fe3b34dbeac8fe34ac87853dd34eae1492aa034e56de511186 pool/main/libu/libutempter/libutempter0_1.2.1-3build1_arm64.deb
tmux 85a1062c486764bf8dbe90aeebad612e3a9aefa538777fdd22324ba4662b666e pool/main/t/tmux/tmux_3.4-1build1_arm64.deb
PINS

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-tools.sh
source "$script_dir/ci-tools.sh"
export -f ci_tools_curl
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/noble-$tool.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
files=()
for i in "${!paths[@]}"; do
  file=$work/${names[i]}
  url=$(ci_tools__seamed_url "$mirror/${paths[i]}")
  status=0
  if [ -n "$cap" ]; then
    timeout --kill-after=1s "${cap}s" bash -c 'ci_tools_curl "$@"' _ "$file" 10 "$url" || status=$?
  else
    ci_tools_curl "$file" 10 "$url" || status=$?
  fi
  if [ "$status" -ne 0 ]; then
    echo "::error::install-noble-packages.sh: ${names[i]} did not download from $url (exit $status), so nothing is installed" >&2
    exit 1
  fi
  if ! printf '%s  %s\n' "${digests[i]}" "$file" | sha256sum --check --strict; then
    echo "::error::install-noble-packages.sh: ${names[i]} is not the package its pin ${digests[i]} names, so nothing is installed" >&2
    exit 1
  fi
  files+=("$file")
done

sudo=()
[ "$(id -u)" -eq 0 ] || sudo=(sudo)
if ! "${sudo[@]}" dpkg -G -i "${files[@]}"; then
  echo "::error::install-noble-packages.sh: dpkg did not install ${names[*]}" >&2
  exit 1
fi
"${probe[@]}"
