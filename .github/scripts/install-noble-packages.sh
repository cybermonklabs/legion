#!/usr/bin/env bash
# install-noble-packages.sh <zsh|tmux>: the runner's zsh or tmux when it runs, else Ubuntu 24.04's
# (noble's) packages of it, fetched from Ubuntu's pool at the paths pinned below and installed
# with dpkg. It reads no apt index and runs no apt-get.
#
# It returns at once when `zsh --version` or `tmux -V` succeeds. Else it reads the architecture
# with `dpkg --print-architecture` and fetches each package pinned for that tool and architecture
# from the two sources of that architecture's pool, the cloud mirror first, as the runner image's
# own apt does, and then Ubuntu's own:
#   amd64  azure.archive.ubuntu.com/ubuntu, then archive.ubuntu.com/ubuntu
#   arm64  azure.ports.ubuntu.com/ubuntu-ports, then ports.ubuntu.com/ubuntu-ports
# Each request goes through ci-tools.sh's ci_tools_curl over https alone, for the request and every
# redirect it follows (`--proto` and `--proto-redir`). Each package is held to its pin with
# `sha256sum --check --strict`, whichever source served it, and a difference refuses before dpkg
# runs. Then `dpkg -G -i` installs them all, through sudo unless it runs as root: -G keeps a newer
# copy of a library the runner already holds.
#
# A source that stalls does not hold a fetch. Each source takes ci_tools_curl's whole ladder (10 s
# per attempt, and new attempts for 120 s or for the CI_TOOLS_RETRY_WINDOW its step sets), and
# where that ladder ends on a fault of the network (network_fault, below), the next source is
# asked for the same file. Every other end is final, and no other source is asked: an answer that
# a retry cannot change, such as a 404, which stays one request; an error of this run, such as a
# protocol `--proto` leaves out or a file it cannot write; and bytes of another sha256, which
# another source's bytes must not hide. The source that served a package is the one the next
# package asks first, so a source that stalls takes one ladder and not one for each package. The
# log names the address each package came from.
# At the worst a package takes one ladder of each source. The steps that use the two actions take
# limits sized from these ladders (`.github/scripts/step_limits_bounds.py#BOUNDS`).
#
# Each pin is its package's SHA256 in Ubuntu's noble index (dists/noble/main/binary-<arch>/Packages.gz),
# which dists/noble/InRelease signs: check that signature and that index's digest before a pin
# changes. Tests reach a local pool through ci-tools.sh's CI_TOOLS_URL_BASE seam, over http, which
# ci_tools__store_proto admits beside https only under CI_TOOLS_REDIRECT_HTTP=1, a test's setting
# that no workflow and no action sets. That seam replaces a source's scheme and host, so under it
# the two sources are one address: the tests of the two sources leave it empty, and put a curl of
# their own first on PATH that sends each source's requests to a stand-in.
#
# Run: .github/scripts/install-noble-packages.sh zsh
# CI runs it through .github/actions/install-zsh and .github/actions/install-tmux.
set -euo pipefail

tool=${1:-}
case $tool in
  zsh) probe=(zsh --version) ;;
  tmux) probe=(tmux -V) ;;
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
  amd64) sources=(https://azure.archive.ubuntu.com/ubuntu https://archive.ubuntu.com/ubuntu) ;;
  arm64) sources=(https://azure.ports.ubuntu.com/ubuntu-ports https://ports.ubuntu.com/ubuntu-ports) ;;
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
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/noble-$tool.XXXXXX")
trap 'rm -rf -- "$work"' EXIT

# network_fault <ci_tools_curl's status> <what it wrote on standard error>: whether a fetch ended on
# a fault of the network, which another source may not share. That is curl's exit for a name that
# did not resolve (6), a connection that was not made (7) or was lost (16, 18, 52, 55, 56, 92), a
# TLS handshake that did not complete (35) and an attempt that reached its `--max-time` (28), which
# is how a source that takes a connection and sends nothing ends. It is also ci_tools_curl's 22
# where the status its line ends in is a 408, a 429 or a 5xx: the answers its ladder tries again,
# here one that outlasted it.
# Any other status is no such fault: a 22 for any other answer, and each exit that says nothing of
# the source, as 1 (a protocol `--proto` leaves out) and 23 (a file this run cannot write) do.
network_fault() {
  case $1 in
    6 | 7 | 16 | 18 | 28 | 35 | 52 | 55 | 56 | 92) return 0 ;;
    22)
      case ${2##*The requested URL returned error: } in
        408 | 429 | 5??) return 0 ;;
      esac
      ;;
  esac
  return 1
}

proto=$(ci_tools__store_proto)
files=()
# The source the next package asks first, by its place in sources: the one that served the last.
first=0
for i in "${!paths[@]}"; do
  file=$work/${names[i]}
  for tried in "${!sources[@]}"; do
    at=$(((first + tried) % ${#sources[@]}))
    url=$(ci_tools__seamed_url "${sources[at]}/${paths[i]}")
    status=0
    # What the fetch wrote on standard error is kept for network_fault, and then written there.
    said=$(ci_tools_curl "$file" 10 "$url" --proto "$proto" --proto-redir "$proto" 2>&1) || status=$?
    [ -z "$said" ] || printf '%s\n' "$said" >&2
    [ "$status" -ne 0 ] || break
    if [ $((tried + 1)) -eq ${#sources[@]} ] || ! network_fault "$status" "$said"; then
      echo "::error::install-noble-packages.sh: ${names[i]} did not download from $url (exit $status), so nothing is installed" >&2
      exit 1
    fi
    echo "::warning::install-noble-packages.sh: ${names[i]} did not download from $url (exit $status), a fault of the network, so the next source is asked" >&2
  done
  first=$at
  if ! printf '%s  %s\n' "${digests[i]}" "$file" | sha256sum --check --strict; then
    echo "::error::install-noble-packages.sh: from $url, ${names[i]} is not the package its pin ${digests[i]} names, so nothing is installed" >&2
    exit 1
  fi
  echo "install-noble-packages.sh: ${names[i]} came from $url"
  files+=("$file")
done

sudo=()
[ "$(id -u)" -eq 0 ] || sudo=(sudo)
if ! "${sudo[@]}" dpkg -G -i "${files[@]}"; then
  echo "::error::install-noble-packages.sh: dpkg did not install ${names[*]}" >&2
  exit 1
fi
"${probe[@]}"
