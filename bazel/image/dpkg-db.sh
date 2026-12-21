#!/usr/bin/env bash
# dpkg_db's action (bazel/image/dpkg.bzl): writes <out>, a gzip layer of the dpkg database an
# apt-get install of index.tsv's packages over the base leaves, which rules_distroless writes none
# of over a base:
#
# - /var/lib/dpkg/status: each package's control stanza that the base does not list as installed
#   at its version, with `Status: install ok installed` after its Package field and, where it has
#   conffiles, their Conffiles field (each path and the md5 of its content in the data tar) before
#   its Description; and each stanza of <base_status> but those of these packages, which they
#   upgrade or install again; every stanza sorted by name;
# - /var/lib/dpkg/info/<package>.<member>: each such package's control members but `control`
#   itself (md5sums, conffiles, the maintainer scripts and the rest), with their modes, and
#   <package>.list, `/.` and each path of its data tar as the package ships it, which is what dpkg
#   records on a merged-/usr system too. A Multi-Arch: same package's files are named
#   <package>:<architecture>, as dpkg names them.
#
# It fails when two stanzas of the status would share a package name.
#
# Usage: dpkg-db.sh <bsdtar> <index.tsv> <base_status> <out>
set -euo pipefail

bsdtar=$1 index=$2 base_status=$3 out=$4
work=$(mktemp -d "${TMPDIR:-/tmp}/dpkg-db.XXXXXX")
trap 'rm -rf "$work"' EXIT
root=$work/root
info=$root/var/lib/dpkg/info
mkdir -p "$info" "$work/stanzas"

# Each base stanza, one file each, named for its package in order, and the installed pairs.
awk -v dir="$work/base" 'BEGIN { RS = ""; system("mkdir -p " dir) } {
  package = version = status = ""
  n = split($0, lines, "\n")
  for (i = 1; i <= n; i++) {
    if (lines[i] ~ /^Package:/) { package = lines[i]; sub(/^Package:[ \t]*/, "", package) }
    if (lines[i] ~ /^Version:/) { version = lines[i]; sub(/^Version:[ \t]*/, "", version) }
    if (lines[i] ~ /^Status:/) { status = lines[i]; sub(/^Status:[ \t]*/, "", status) }
  }
  file = sprintf("%s/%06d", dir, NR)
  print $0 "\n" > file
  close(file)
  print package "\t" version "\t" status "\t" file
}' "$base_status" > "$work/base.tsv"

: > "$work/named"
while IFS=$'\t' read -r name version data control; do
  if awk -F '\t' -v name="$name" -v version="$version" '
    $1 == name && $2 == version && $3 == "install ok installed" { found = 1 }
    END { exit !found }
  ' "$work/base.tsv"; then
    continue
  fi
  echo "$name" >> "$work/named"
  members=$work/control/$name
  mkdir -p "$members"
  "$bsdtar" -xpf "$control" -C "$members"
  arch=$(awk '/^Architecture:/ { print $2; exit }' "$members/control")
  if grep -qx 'Multi-Arch: same' "$members/control"; then
    file_name=$name:$arch
  else
    file_name=$name
  fi
  for member in "$members"/*; do
    [ "${member##*/}" != control ] || continue
    cp -p "$member" "$info/$file_name.${member##*/}"
  done
  "$bsdtar" -tf "$data" | awk '
    $0 == "./" { print "/."; next }
    { sub(/^\./, ""); sub(/\/$/, ""); print }
  ' > "$info/$file_name.list"

  conffiles=""
  if [ -f "$members/conffiles" ]; then
    while read -r first rest; do
      if [ "$first" = remove-on-upgrade ]; then
        continue
      fi
      [ -n "$first" ] || continue
      mkdir -p "$work/conffiles/$name"
      "$bsdtar" -xf "$data" -C "$work/conffiles/$name" ".$first"
      sum=$(md5sum < "$work/conffiles/$name$first")
      conffiles+=" $first ${sum%% *}"$'\n'
    done < "$members/conffiles"
  fi
  awk -v conffiles="$conffiles" '
    /^Package:/ { print; print "Status: install ok installed"; next }
    /^Description:/ && conffiles != "" { printf "Conffiles:\n%s", conffiles; conffiles = "" }
    { print }
    END { if (conffiles != "") printf "Conffiles:\n%s", conffiles }
  ' "$members/control" > "$work/stanzas/$name"
  echo >> "$work/stanzas/$name"
done < "$index"

# The status: each base stanza of a package index.tsv does not name, and each new stanza, by name.
awk -F '\t' 'FNR == NR { named[$1] = 1; next } !($1 in named) { print $1 "\t" $4 }' \
  "$work/named" "$work/base.tsv" > "$work/entries"
for stanza in "$work/stanzas"/*; do
  [ -e "$stanza" ] || continue
  printf '%s\t%s\n' "${stanza##*/}" "$stanza" >> "$work/entries"
done
LC_ALL=C sort -t $'\t' -k1,1 "$work/entries" > "$work/sorted"
duplicates=$(cut -f 1 "$work/sorted" | uniq -d)
if [ -n "$duplicates" ]; then
  echo "dpkg_db: the status would hold two stanzas of each of: $duplicates" >&2
  exit 1
fi
cut -f 2 "$work/sorted" | while read -r stanza; do cat "$stanza"; done > "$root/var/lib/dpkg/status"

# The layer: every file and directory of the tree, root-owned, at time 0. A control member keeps
# its mode from the control tar; what this script writes takes dpkg's, whatever the action's umask.
{
  echo "#mtree"
  (cd "$root" && find . -mindepth 1 | LC_ALL=C sort) | while read -r path; do
    if [ -d "$root/$path" ]; then
      echo "$path type=dir uid=0 gid=0 uname=root gname=root mode=0755 time=0"
      continue
    fi
    case $path in
      ./var/lib/dpkg/status | *.list) mode=0644 ;;
      *) mode=$(stat -c %a "$root/$path") ;;
    esac
    echo "$path type=file uid=0 gid=0 uname=root gname=root mode=$mode time=0 contents=$root/${path#./}"
  done
} > "$work/layer.mtree"
"$bsdtar" -cf "$out" --format=gnutar --gzip --options 'gzip:!timestamp' @"$work/layer.mtree"
