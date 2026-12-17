#!/usr/bin/env bash
# install.sh --pins | <directory>
#
# --pins prints `pins=<sha256 of packages.txt>`. The action's restore and ci-caches.yaml's zsh-debs
# job both put it in the Actions cache key, so a new pin is a new entry.
#
# <directory> leaves each package packages.txt pins in that directory and prints its path. A file
# already there, which the action restored from the cache, is held to its pin. A missing one comes
# from ports.ubuntu.com, or from Launchpad, which serves the same files, where ports did not serve
# it. Bytes other than the pin fail the run whichever source served them, and no other source is
# read after them, since other bytes are no outage.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
pins=${INSTALL_ZSH_PINS:-$script_dir/packages.txt}
primary=${INSTALL_ZSH_PORTS:-https://ports.ubuntu.com/ubuntu-ports/pool/main/z/zsh}
second=${INSTALL_ZSH_LAUNCHPAD:-https://launchpad.net/ubuntu/+archive/primary/+files}

fail() {
  printf '::error::install-zsh: %s\n' "$*" >&2
  exit 1
}

sha256() {
  local sum
  sum=$(sha256sum < "$1") || return 1
  printf '%s\n' "${sum%% *}"
}

if [[ $# == 1 && $1 == --pins ]]; then
  digest=$(sha256 "$pins") || fail "cannot read $pins"
  printf 'pins=%s\n' "$digest"
  exit 0
fi
if [[ $# != 1 || -z $1 || $1 == -* ]]; then
  fail 'usage: install.sh --pins | <directory>'
fi
dir=$1
mapfile -t rows < "$pins"

# shellcheck source=.github/scripts/ci-tools.sh
. "$script_dir/../../scripts/ci-tools.sh"

# A source may redirect within its own scheme alone: Launchpad answers with a 303 to
# launchpadlibrarian.net.
fetch() {
  local scheme=${1%%://*}
  ci_tools_curl "$3" 20 "$1/$2" --proto "=$scheme" --proto-redir "=$scheme"
}

mkdir -p -- "$dir"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

count=0
primary_down=false
for row in "${rows[@]}"; do
  [[ -n $row && $row != '#'* ]] || continue
  read -r name digest rest <<<"$row"
  if [[ ! $name =~ ^[A-Za-z0-9.+~_-]+\.deb$ || ! $digest =~ ^[0-9a-f]{64}$ || -n $rest ]]; then
    fail "$pins: not a <file> <sha256> row: $row"
  fi
  count=$((count + 1))
  file=$dir/$name
  if [[ -e $file ]]; then
    got=$(sha256 "$file") || fail "cannot read $file"
    [[ $got == "$digest" ]] || fail "$file holds sha256 $got, not the pinned $digest"
    printf 'install-zsh: %s: kept the restored file, sha256 %s\n' "$name" "$digest" >&2
    printf '%s\n' "$file"
    continue
  fi

  part=$work/$name
  from=''
  if [[ $primary_down == false ]]; then
    if fetch "$primary" "$name" "$part"; then
      from=$primary
    else
      status=$?
      # An outage outlasts one package, so the packages after this one skip that host's ladder.
      primary_down=true
      printf 'install-zsh: %s: %s did not serve it (curl exit %s); reading %s from here on\n' \
        "$name" "$primary" "$status" "$second" >&2
    fi
  fi
  if [[ -z $from ]]; then
    fetch "$second" "$name" "$part" ||
      fail "$name: no source served it: $primary did not, and $second gave curl exit $?"
    from=$second
  fi
  got=$(sha256 "$part") || fail "cannot read $part"
  [[ $got == "$digest" ]] || fail "$name: $from served sha256 $got, not the pinned $digest"
  mv -- "$part" "$file"
  printf 'install-zsh: %s: %s served it, sha256 %s\n' "$name" "$from" "$digest" >&2
  printf '%s\n' "$file"
done
((count > 0)) || fail "$pins pins no package"
