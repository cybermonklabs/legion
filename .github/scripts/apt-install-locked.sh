#!/bin/sh
# Install one architecture's authenticated apt download closure, without resolving
# an unrecorded package.
#
#   apt-install-locked.sh <lock directory> <stem>
#       from the lock's snapshot sources: the capture's check that a lock installs.
#   apt-install-locked.sh --offline <archives> <lock directory> <stem>
#       from the archives the lock's rows name in <archives>, each held to its SHA-256, with no
#       source and no `apt-get update`: a CI image recipe's RUN, which has no network.
#
# Either way each installed version is held to the lock afterwards. Keep apt-lock-lib.sh beside
# this script. APT_LOCK_CAPTURE_DIR, when set by the capture generator, retains commands, raw
# outputs and statuses outside the disposable apt work directory. Normal image installs require
# no capture env.
set -eu
export LC_ALL=C DEBIAN_FRONTEND=noninteractive
script_dir=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
# shellcheck source=.github/scripts/apt-lock-lib.sh
. "$script_dir/apt-lock-lib.sh"
offline=
if [ "${1:-}" = --offline ]; then
  [ "$#" -ge 2 ] || apt_die 'usage: apt-install-locked.sh --offline <archives> <lock directory> <stem>'
  offline=$2
  shift 2
  [ -d "$offline" ] || apt_die "no archives directory: $offline"
fi
[ "$#" -eq 2 ] || apt_die 'usage: apt-install-locked.sh [--offline <archives>] <lock directory> <stem>'
lock_dir=$1
stem=$2
apt_stem_ok "$stem" || apt_die "invalid lock stem: $stem"
architecture=$(apt_run architecture dpkg --print-architecture)
lock=$lock_dir/$stem.$architecture.lock
[ -r "$lock" ] || apt_die "missing lock for running architecture $architecture: $lock"
work=$(mktemp -d "${TMPDIR:-/var/tmp}/apt-locked.XXXXXXXX")
# apt drops download and signature work to _apt. Every input below is public.
chmod 0755 "$work"

cleanup() {
  status=$?
  trap - 0
  trap '' HUP INT TERM
  set +e
  restore_failed=0
  if ! apt_restore_sources "$work"; then
    printf 'apt lock: failed to restore apt sources from %s\n' "$work" >&2
    status=1
    restore_failed=1
  fi
  if [ -f "$work/transients.paths" ]; then
    while IFS= read -r path; do
      if ! rm -rf -- "$path"; then
        printf 'apt lock: failed to remove generated %s\n' "$path" >&2
        status=1
        restore_failed=1
        continue
      fi
      saved=$work/transients$path
      if [ -e "$saved" ] || [ -L "$saved" ]; then
        if ! mv -- "$saved" "$path"; then
          printf 'apt lock: failed to restore %s from %s\n' "$path" "$saved" >&2
          status=1
          restore_failed=1
        fi
      fi
    done < "$work/transients.paths"
  fi
  if [ "$restore_failed" -eq 0 ]; then
    rm -rf -- "$work"
  else
    # Keep failed restoration evidence, rather than deleting the original state.
    printf 'apt lock: failed; remaining work and saved state: %s\n' "$work" >&2
  fi
  exit "$status"
}
trap cleanup 0
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

apt_metadata lock "$lock" > "$work/metadata"
locked_architecture=$(apt_field "$work/metadata" architecture)
[ "$locked_architecture" = "$architecture" ] || apt_die "$lock names architecture $locked_architecture, running architecture is $architecture"
apt_lock_rows "$lock" "$architecture" > "$work/rows"
mkdir -p "$work/lists/partial" "$work/archives/partial"

set --
if [ -n "$offline" ]; then
  # The prepared files are checked before apt reads one of them; apt then gets their paths and
  # no source, so it installs exactly these archives or fails on a dependency they lack.
  awk '{ print $5, $4 }' "$work/rows" | apt_check_files "$offline"
  while read -r name version arch sha256 filename url; do
    set -- "$@" "$offline/$filename"
  done < "$work/rows"
  mkdir "$work/no-sources"
  if [ "$#" -gt 0 ]; then
    apt_get install "$work" \
      -o Dir::Etc::SourceList=/dev/null -o "Dir::Etc::SourceParts=$work/no-sources" \
      install --no-download --no-install-recommends -y "$@"
  fi
else
  suite=$(apt_field "$work/metadata" suite)
  snapshot=$(apt_field "$work/metadata" snapshot)
  distribution=$(apt_field "$work/metadata" distribution)
  pgdg_suite=$(apt_field "$work/metadata" pgdg_suite)
  key_file=
  if [ -n "$pgdg_suite" ]; then
    key_sha256=$(apt_field "$work/metadata" pgdg_key_sha256)
    key_spec=$(apt_field "$work/metadata" pgdg_key)
    key_url=${key_spec%% *}
    key_file=$work/pgdg.asc
    if [ -r /etc/apt/keyrings/pgdg.asc ]; then
      apt_run pgdg-key-copy cp /etc/apt/keyrings/pgdg.asc "$key_file"
    else
      apt_run pgdg-key-fetch curl -fsSL -o "$key_file" "$key_url"
    fi
    chmod 0644 "$key_file"
    printf '%s  %s\n' "$key_sha256" "$key_file" > "$work/key.sha256"
    apt_run pgdg-key-check sha256sum --check --strict "$work/key.sha256"
  fi

  # Retain any pre-existing log/aux-cache state, cleaning only what this transaction
  # creates. The normal slim bases have none; after transactions work either way.
  for path in /var/log/apt /var/log/dpkg.log /var/log/alternatives.log /var/cache/ldconfig/aux-cache; do
    saved=$work/transients$path
    mkdir -p "$(dirname -- "$saved")"
    if [ -e "$path" ] || [ -L "$path" ]; then
      cp -a -- "$path" "$saved"
    fi
    printf '%s\n' "$path" >> "$work/transients.paths"
    rm -rf -- "$path"
  done
  apt_save_sources "$work"
  apt_sources "$distribution" "$suite" "$snapshot" "$pgdg_suite" "$key_file"

  # Private lists and archives cannot borrow an unrecorded package or a stale index
  # from the base. Disabling binary cache files leaves no generated *.bin behind.
  apt_get update "$work" update --error-on=any

  # Re-download every lock row even if the same version is installed in this base.
  # Otherwise apt would omit its deb and the lock's exact file set could not be
  # checked. Packages already supplied by the base/after state and absent from the
  # download closure are left alone.
  while read -r name version arch sha256 filename url; do
    target=$name
    [ "$arch" = all ] || target=$name:$arch
    set -- "$@" "$target=$version"
  done < "$work/rows"
  if [ "$#" -gt 0 ]; then
    apt_get download "$work" install --download-only --reinstall --no-install-recommends -y "$@"
  fi

  awk '{ print $5 }' < "$work/rows" > "$work/expected-files.unsorted"
  sort "$work/expected-files.unsorted" > "$work/expected-files"
  apt_run deb-inventory find "$work/archives" -name '*.deb' -print > "$work/debs.paths"
  : > "$work/downloaded-files.unsorted"
  while IFS= read -r deb; do
    [ -f "$deb" ] && [ ! -L "$deb" ] || apt_die "download is not a regular deb file: $deb"
    printf '%s\n' "${deb#"$work/archives/"}" >> "$work/downloaded-files.unsorted"
  done < "$work/debs.paths"
  sort "$work/downloaded-files.unsorted" > "$work/downloaded-files"
  if ! cmp -s "$work/expected-files" "$work/downloaded-files"; then
    printf 'apt lock: %s downloaded a different deb set; expected, then actual:\n' "$lock" >&2
    cat "$work/expected-files" "$work/downloaded-files" >&2
    apt_die 'extra or missing deb; refusing installation'
  fi
  : > "$work/debs.sha256"
  while read -r name version arch sha256 filename url; do
    printf '%s  %s\n' "$sha256" "$work/archives/$filename" >> "$work/debs.sha256"
  done < "$work/rows"
  if [ -s "$work/debs.sha256" ]; then
    apt_run deb-check sha256sum --check --strict "$work/debs.sha256"
  fi
  if [ "$#" -gt 0 ]; then
    apt_get install "$work" install --no-download --reinstall --no-install-recommends -y "$@"
  fi
fi

while read -r name version arch sha256 filename url; do
  target=$name
  [ "$arch" = all ] || target=$name:$arch
  # shellcheck disable=SC2016 # dpkg-query expands these fields, not the shell.
  installed=$(apt_run "after-$name-$arch" dpkg-query -W -f '${db:Status-Status} ${Version} ${Architecture}\n' "$target")
  [ "$installed" = "installed $version $arch" ] || apt_die "$name: expected installed $version $arch, got $installed"
done < "$work/rows"
# A package supplied by the pinned base or an after lock need not have a download
# row, but each original requested package must still be installed, at the version a request
# names for it.
packages=$(apt_field "$work/metadata" packages)
for requested in $packages; do
  name=${requested%%=*}
  if [ "$name" = "$requested" ]; then
    # shellcheck disable=SC2016 # dpkg-query expands the field.
    installed=$(apt_run "requested-$name" dpkg-query -W -f '${db:Status-Status}\n' "$name")
    [ "$installed" = installed ] || apt_die "requested package is not installed: $name"
  else
    # shellcheck disable=SC2016 # dpkg-query expands the fields.
    installed=$(apt_run "requested-$name" dpkg-query -W -f '${db:Status-Status} ${Version}\n' "$name")
    [ "$installed" = "installed ${requested#*=}" ] || apt_die "requested package $requested is installed at ${installed#installed }"
  fi
done
# shellcheck disable=SC2016 # Keep the real complete installed-package capture.
apt_run installed-packages dpkg-query -W -f '${Package} ${Version}\n'
printf 'apt lock: installed and verified %s\n' "$lock"
