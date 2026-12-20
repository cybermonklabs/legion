#!/usr/bin/env bash
# install.sh --pins | <directory>
#
# --pins prints the part of the Actions cache key that the action's restore and ci-caches.yaml's
# zsh-debs job share. <directory> gets each package packages.txt pins, and its path is printed.
. "$(dirname "${BASH_SOURCE[0]}")/../../scripts/ci-log-command.sh" || exit "$?"
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
pins=${INSTALL_ZSH_PINS:-$script_dir/packages.txt}
# Launchpad serves the same files as the archive.
sources=(
  "${INSTALL_ZSH_PORTS:-https://ports.ubuntu.com/ubuntu-ports/pool/main/z/zsh}"
  "${INSTALL_ZSH_LAUNCHPAD:-https://launchpad.net/ubuntu/+archive/primary/+files}"
)

fail() {
  { printf 'install-zsh: %s' "$*" | ci_log_command error || exit "$?"; }
  exit 1
}

hold() {
  local sum
  sum=$(sha256sum < "$1") || fail "cannot read $1"
  sum=${sum%% *}
  [[ $sum == "$2" ]] || fail "$3 sha256 $sum, not the pinned $2"
}

if [[ $# == 1 && $1 == --pins ]]; then
  sum=$(sha256sum < "$pins") || fail "cannot read $pins"
  printf 'pins=%s\n' "${sum%% *}"
  exit 0
fi
if [[ $# != 1 || -z $1 || $1 == -* ]]; then
  fail 'usage: install.sh --pins | <directory>'
fi
dir=$1
names=()
digests=()
mapfile -t rows < "$pins"
for row in "${rows[@]}"; do
  [[ -n $row && $row != '#'* ]] || continue
  read -r name digest rest <<<"$row"
  if [[ ! $name =~ ^[A-Za-z0-9.+~_-]+\.deb$ || ! $digest =~ ^[0-9a-f]{64}$ || -n $rest ]]; then
    fail "$pins: not a <file> <sha256> row: $row"
  fi
  names+=("$name")
  digests+=("$digest")
done
((${#names[@]} > 0)) || fail "$pins pins no package"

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

for i in "${!names[@]}"; do
  name=${names[i]}
  digest=${digests[i]}
  file=$dir/$name
  if [[ -e $file ]]; then
    hold "$file" "$digest" "$file holds"
    printf 'install-zsh: %s: kept the restored file, sha256 %s\n' "$name" "$digest" >&2
    printf '%s\n' "$file"
    continue
  fi

  part=$work/$name
  from=''
  failures=''
  for source in "${sources[@]}"; do
    if fetch "$source" "$name" "$part"; then
      from=$source
      break
    else
      status=$?
    fi
    # curl's exit 23 is this run failing to write the file, which no other source cures.
    ((status != 23)) || fail "$name: this run could not write $part (curl exit 23)"
    failures+="; $source: curl exit $status"
    printf 'install-zsh: %s: %s did not serve it (curl exit %s)\n' "$name" "$source" "$status" >&2
  done
  [[ -n $from ]] || fail "$name: no source served it$failures"
  # An outage outlasts one package, so the source that served goes first for the packages after it.
  if [[ $from != "${sources[0]}" ]]; then sources=("$from" "${sources[0]}"); fi
  # Other bytes are no outage, so no other source is read after them.
  hold "$part" "$digest" "$name: $from served"
  mv -- "$part" "$file"
  printf 'install-zsh: %s: %s served it, sha256 %s\n' "$name" "$from" "$digest" >&2
  printf '%s\n' "$file"
done
