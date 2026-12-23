#!/usr/bin/env bash
# Identify the Debian system programs and libraries that cached tests may use.
# Declared tools have their own runfile keys and do not belong in this list.
set -euo pipefail
export LC_ALL=C

manifest=
case "$#:${1:-}" in
  0:) ;;
  2:--manifest)
    manifest=$2
    mkdir -p -- "$manifest"
    ;;
  *)
    echo 'usage: platform-identity.sh [--manifest DIR]' >&2
    exit 2
    ;;
esac

programs=(
  ar as awk base64 basename bash blkid busybox bwrap cat cc chmod cksum cmp codegraph comm cp
  curl cut dash pulumi-language-go pulumi-language-yaml
  date dd df diff dirname docker du echo env false file find fish flock gcc getconf getent getopt
  git grep groups gzip head iconv id install ip jq kill ld ldd ln locale ls lsb_release lscpu mkdir
  mkfifo mkfs.ext4 mktemp mount mv nice nm nohup nproc od openssl paste perl pgrep pkg-config pkill printenv
  ps python python3 readelf readlink realpath rm rmdir sed seq setpriv setsid sh sha256sum shasum
  sleep sort split ssh ssh-keygen stat stdbuf strace sudo systemd-run tac tail taskset tee test
  timeout touch tput tr tree true umount uname uniq unshare unzip wc weed wget whoami xargs yes zsh
)
extra_packages=(
  libpython3.12-stdlib libpython3.12-minimal python3-yaml perl-modules-5.38 libmagic-mgc
  ncurses-base ncurses-term locales libc-bin
)
if [[ -n ${LEGION_PLATFORM_EXTRA_PACKAGE:-} ]]; then
  extra_packages+=("$LEGION_PLATFORM_EXTRA_PACKAGE")
fi
system_path=${LEGION_PLATFORM_PATH:-/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin}

command -v dpkg-query >/dev/null || {
  echo 'platform-identity: no dpkg-query on this machine' >&2
  exit 1
}
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

dpkg_failed() {
  { grep -v -e 'no path found matching pattern' -e 'no packages found matching' "$work/dpkg-error" || true; } |
    sed 's/^/platform-identity: /' >&2
  echo "platform-identity: dpkg-query $1 $2, so this runner gives no LEGION_PLATFORM" >&2
  exit 1
}

: >"$work/programs"
: >"$work/absent"
: >"$work/candidates"
for name in "${programs[@]}"; do
  if ! path=$(PATH=$system_path type -P "$name" 2>/dev/null) || [[ -z $path ]]; then
    echo "absent $name" >>"$work/programs"
    continue
  fi
  resolved=$(realpath "$path")
  echo "$name $resolved" >>"$work/programs"
  echo "$resolved" >>"$work/candidates"
  { ldd "$resolved" 2>/dev/null || true; } |
    sed -n 's/.*=> \(\/[^ ]*\) .*/\1/p; s/^[[:space:]]*\(\/[^ ]*\) (0x.*/\1/p' |
    xargs -r realpath >>"$work/candidates"
done
sort -u -o "$work/candidates" "$work/candidates"

# Debian's package database can record either spelling across the /usr merge.
while read -r file; do
  printf '%s\n' "$file"
  case $file in /usr/*) printf '%s\n' "${file#/usr}" ;; *) printf '/usr%s\n' "$file" ;; esac
done <"$work/candidates" >"$work/asked"
# dpkg-query returns 1 for unknown paths and 2 if it could not read the database.
# shellcheck disable=SC2016
if ! xargs -d '\n' sh -c 'dpkg-query -S "$@"; status=$?; [ "$status" -le 1 ] || exit 255' sh \
  <"$work/asked" >"$work/owners" 2>"$work/dpkg-error"; then
  dpkg_failed '-S' 'exited 2 or more'
fi
sed -n 's/^\(.*\): \(\/.*\)$/\1 \2/p' "$work/owners" | sed 's/, [^ ]*//g' >"$work/owned"
: >"$work/packages"
: >"$work/unowned"
while read -r file; do
  alternate=$(case $file in /usr/*) printf '%s' "${file#/usr}" ;; *) printf '/usr%s' "$file" ;; esac)
  package=$(awk -v a="$file" -v b="$alternate" '$2 == a || $2 == b {print $1; exit}' "$work/owned")
  if [[ -n $package ]]; then
    echo "$package" >>"$work/packages"
  else
    echo "$file" >>"$work/unowned"
  fi
done <"$work/candidates"

installed() {
  local out status=0
  out=$(dpkg-query -W -f='${Status}\t${binary:Package}\n' "$1" 2>"$work/dpkg-error") || status=$?
  [[ $status -le 1 ]] || dpkg_failed "-W $1" "exited $status"
  awk -F '\t' '$1 == "install ok installed" {print $2; exit}' <<<"$out"
}

for package in "${extra_packages[@]}"; do
  found=$(installed "$package")
  if [[ -n $found ]]; then
    echo "$found" >>"$work/packages"
  else
    echo "absent-package $package" >>"$work/absent"
  fi
done

# Include the installed C toolchain and library headers used by cgo.
queue=(gcc libc6-dev)
declare -A visited=()
while ((${#queue[@]})); do
  name=${queue[0]}
  queue=("${queue[@]:1}")
  package=$(installed "$name")
  [[ -n $package && -z ${visited[$package]:-} ]] || continue
  visited[$package]=1
  echo "$package" >>"$work/packages"
  depends=$(dpkg-query -W -f='${Depends},${Pre-Depends}' "$package" 2>"$work/dpkg-error") ||
    dpkg_failed "-W $package" "exited $? for an installed package"
  while IFS= read -r group; do
    read -r -a alternatives <<<"${group//|/ }"
    for alternative in "${alternatives[@]}"; do
      found=$(installed "${alternative%%:*}")
      if [[ -n $found ]]; then
        queue+=("$alternative")
        break
      fi
    done
  done < <(printf '%s\n' "$depends" | tr ',' '\n' | sed 's/([^)]*)//g')
done
if [[ -e /usr/lib/locale/locale-archive ]]; then
  echo /usr/lib/locale/locale-archive >>"$work/unowned"
fi
sort -u -o "$work/packages" "$work/packages"
sort -u -o "$work/unowned" "$work/unowned"

: >"$work/owned-files"
while read -r package; do
  listed=$(dpkg-query -L "$package" 2>"$work/dpkg-error" </dev/null) ||
    dpkg_failed "-L $package" "exited $? for an installed package"
  paths=$(grep '^/' <<<"$listed" || true)
  [[ -n $paths ]] || dpkg_failed "-L $package" 'listed no file of an installed package'
  { grep -v -E '^(/etc/|/usr/share/(doc|man|info|lintian|bug|locale)/)' <<<"$paths" || true; } |
    awk -v p="$package" '{print p "\t" $0}' >>"$work/owned-files"
done <"$work/packages"

: >"$work/links"
cut -f2 "$work/owned-files" | sort -u | while read -r file; do
  if [[ -L $file ]]; then
    printf 'link:%s  %s\n' "$(readlink "$file")" "$file" >>"$work/links"
  elif [[ -f $file ]]; then
    printf '%s\n' "$file"
  fi
done >"$work/regular"
{
  xargs -d '\n' -r -P "$(nproc)" -n 256 sha256sum <"$work/regular"
  cat "$work/links"
} | sort -u -k2 >"$work/files"

if [[ -n $manifest ]]; then
  while read -r package; do
    awk -F '\t' -v p="$package" '
      NR == FNR { if ($1 == p) want[$2] = 1; next }
      { at = index($0, "  "); if (substr($0, at + 2) in want) print }
    ' "$work/owned-files" "$work/files" >"$work/package-sums"
    version=$(dpkg-query -W -f='${Version}' "$package" 2>"$work/dpkg-error") ||
      dpkg_failed "-W $package" 'could not read the installed package version'
    printf '%s %s %s %s\n' "$package" "$version" "$(wc -l <"$work/package-sums")" \
      "$(sha256sum <"$work/package-sums" | cut -c1-64)"
  done <"$work/packages" >"$manifest/packages.txt"
  sed 's/^absent-package /absent-package:/; s/$/ - 0 -/' "$work/absent" >>"$manifest/packages.txt"
fi
while read -r file; do
  sum=$(sha256sum "$file")
  printf '%s\n' "$sum" >>"$work/files"
  if [[ -n $manifest ]]; then
    printf 'unowned:%s - 1 %s\n' "$file" "${sum%% *}" >>"$manifest/packages.txt"
  fi
done <"$work/unowned"
{ grep '^absent ' "$work/programs" || true; } >>"$work/files"
cat "$work/absent" >>"$work/files"
sort -u -k2 -o "$work/files" "$work/files"

if [[ -n $manifest ]]; then
  cp "$work/files" "$manifest/files.txt"
  cp "$work/programs" "$manifest/programs.txt"
fi
# A command can resolve to another file already in the inventory. Key its name
# and resolved path as well as the bytes of the selected files.
printf 'LEGION_PLATFORM=%s\n' "$(cat "$work/programs" "$work/files" | sha256sum | cut -c1-64)"
