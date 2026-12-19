#!/usr/bin/env bash
# deb_layer's action (bazel/image/dpkg.bzl): writes <out>, a gzip layer of the data tars of every
# package of index.tsv the base does not hold, as apt-get install over the base leaves their files.
#
# - A package whose name and version <base_status> lists with `Status: install ok installed` is
#   the base's, so its files come from the base; one the base holds at another version is in the
#   layer, as apt upgrades it.
# - The data tars are merged in name order, with ./bin/, ./sbin/, ./lib/, ./lib32/, ./lib64/ and
#   ./libx32/ rewritten to their ./usr/ counterparts and those top-level directories dropped, the
#   rewrite rules_distroless's deb_postfix makes for mergedusr: the bases are merged-/usr, and a
#   data tar's ./bin/ entry would replace the base's /bin link.
# - <filters>, the base's dpkg path filters (`path-exclude <glob>` and `path-include <glob>`, the
#   last that matches a path deciding, as dpkg reads them), drop what dpkg would not install; a
#   directory or symlink they drop stays where a path-include's glob up to its first wildcard
#   starts its path, as dpkg keeps it, and a directory stays where an entry under it stays. `-`
#   reads none.
# - <modes> holds `<absolute path>\t<octal mode>` lines, each a mode the layer gives that path in
#   place of its package's; a path no kept package holds fails, naming it.
#
# Usage: deb-layer.sh <bsdtar> <index.tsv> <base_status> <filters|-> <modes> <out>
set -euo pipefail

bsdtar=$1 index=$2 base_status=$3 filters=$4 modes=$5 out=$6
work=$(mktemp -d "${TMPDIR:-/tmp}/deb-layer.XXXXXX")
trap 'rm -rf "$work"' EXIT
fail() {
  echo "deb_layer: $1" >&2
  exit 1
}

# The name and version of each package the base status lists as installed.
awk 'BEGIN { RS = "" } {
  package = version = status = ""
  n = split($0, lines, "\n")
  for (i = 1; i <= n; i++) {
    if (lines[i] ~ /^Package:/) { package = lines[i]; sub(/^Package:[ \t]*/, "", package) }
    if (lines[i] ~ /^Version:/) { version = lines[i]; sub(/^Version:[ \t]*/, "", version) }
    if (lines[i] ~ /^Status:/) { status = lines[i]; sub(/^Status:[ \t]*/, "", status) }
  }
  if (status == "install ok installed") print package "\t" version
}' "$base_status" > "$work/installed"

awk -F '\t' 'FNR == NR { base[$1, $2] = 1; next } !(($1, $2) in base) { print "@" $3 }' \
  "$work/installed" "$index" > "$work/tars"
mapfile -t tars < "$work/tars"
rewrites=()
for dir in bin sbin lib lib32 lib64 libx32; do
  rewrites+=(-s "#^\\./$dir/\\(.\\)#./usr/$dir/\\1#")
done
if [ "${#tars[@]}" = 0 ]; then
  "$bsdtar" -cf "$work/merged.tar" --format=gnutar -T /dev/null
else
  "$bsdtar" -cf "$work/merged.tar" --format=gnutar "${rewrites[@]}" "${tars[@]}"
fi

# Each entry to drop, as a pattern bsdtar's -X reads: ^ and its name with the pattern characters
# escaped. bsdtar matches an unanchored pattern at the start of any path element (./bin would drop
# ./usr/bin), and a pattern ends at any element (a directory's drops what is under it), so a
# directory is dropped only when nothing under it stays.
#
# dpkg keeps a directory or symlink a filter drops where a path-include's glob up to its first *, ?,
# [ or \, less its trailing slashes, starts the entry's path as a string, the path being the entry's
# name less its leading . and a directory's trailing slash; so the slim filters'
# `path-include /usr/share/doc/*/copyright` keeps every directory and symlink under /usr/share/doc/,
# empty or not. That is filter_should_skip, src/main/filters.c:96-130, and the extractor's dropped
# slash, lib/dpkg/tarfn.c:514-518, of dpkg 1.21.23, bookworm's
# (https://sources.debian.org/src/dpkg/1.21.23/src/main/filters.c/#L96); trixie's 1.22.22 has the
# same filters.c, and the slash at tarfn.c:522-526. bsdtar -tv lists the merged tar in the order -t
# does, each line starting with the entry's type.
"$bsdtar" -tf "$work/merged.tar" > "$work/names"
"$bsdtar" -tvf "$work/merged.tar" > "$work/listing"
if [ "$filters" = - ]; then
  : > "$work/filters"
else
  awk '
    { sub(/=/, " ") }
    $1 == "path-exclude" || $1 == "path-include" { print $1 "\t" $2 }
  ' "$filters" > "$work/filters"
fi
cut -f 1 "$modes" > "$work/moded"
awk -F '\t' -v filters="$work/filters" -v moded="$work/moded" -v listing="$work/listing" '
  # A dpkg glob as a regular expression: dpkg matches with fnmatch and no flags, so * and ? match
  # a / too.
  function regex(glob,   out, i, c) {
    out = "^"
    for (i = 1; i <= length(glob); i++) {
      c = substr(glob, i, 1)
      if (c == "*") out = out ".*"
      else if (c == "?") out = out "."
      else if (c == "[") out = out "["
      else if (c == "]") out = out "]"
      else if (index("\\^$.|+(){}", c)) out = out "\\" c
      else out = out c
    }
    return out "$"
  }
  # A glob up to its first wildcard or backslash, less its trailing slashes.
  function literal(glob,   i) {
    for (i = 1; i <= length(glob); i++) if (index("*?[\\", substr(glob, i, 1))) break
    glob = substr(glob, 1, i - 1)
    sub(/\/+$/, "", glob)
    return glob
  }
  BEGIN {
    while ((getline line < filters) > 0) {
      split(line, parts, "\t")
      kinds[++count] = parts[1]
      globs[count] = regex(parts[2])
      literals[count] = literal(parts[2])
    }
    while ((getline line < moded) > 0) if (line != "") override["." line] = 1
  }
  {
    name = $0
    path = name
    sub(/\/$/, "", path)
    getline line < listing
    type = substr(line, 1, 1)
    is_dir[NR] = (type == "d")
    entry[NR] = path
    absolute = substr(path, 2)
    keep = 1
    if (path ~ /^\.\/(bin|sbin|lib|lib32|lib64|libx32)$/) keep = 0
    else {
      for (i = 1; i <= count; i++) if (absolute ~ globs[i]) keep = (kinds[i] == "path-include")
      if (!keep && (type == "d" || type == "l"))
        for (i = 1; i <= count; i++)
          if (kinds[i] == "path-include" && substr(absolute, 1, length(literals[i])) == literals[i]) keep = 1
    }
    if (path in override) keep = 0
    kept[NR] = keep
    if (keep) {
      parent = path
      while (sub(/\/[^\/]*$/, "", parent)) needed[parent] = 1
    }
  }
  END {
    for (i = 1; i <= NR; i++) {
      if (kept[i] || (is_dir[i] && (entry[i] in needed) && entry[i] !~ /^\.\/(bin|sbin|lib|lib32|lib64|libx32)$/)) continue
      pattern = entry[i]
      gsub(/[\\*?[]/, "\\\\&", pattern)
      print "^" pattern
    }
  }
' "$work/names" > "$work/excludes"

# Each moded path, from an mtree line of the merged tar with the mode replaced, its content the
# file taken out of that tar.
: > "$work/moded.mtree"
if [ -s "$modes" ]; then
  echo "#mtree" > "$work/moded.mtree"
  "$bsdtar" -cf "$work/merged.mtree" --format=mtree --options '!all,type,uid,gid,uname,gname,mode,time,link' @"$work/merged.tar"
  mkdir "$work/moded-content"
  while IFS=$'\t' read -r path mode; do
    [ -n "$path" ] || continue
    line=$(awk -v name=".$path" '$1 == name { print; exit }' "$work/merged.mtree")
    [ -n "$line" ] || fail "modes names $path, which no package of the layer holds"
    "$bsdtar" -xf "$work/merged.tar" -C "$work/moded-content" ".$path"
    awk -v mode="$mode" -v contents="$work/moded-content$path" '{
      for (i = 2; i <= NF; i++) if ($i ~ /^mode=/) $i = "mode=" mode
      print $0 " contents=" contents
    }' <<<"$line" >> "$work/moded.mtree"
  done < "$modes"
fi

# The excludes read the merged tar alone: a moded path is one of them, and its mtree line adds it
# back.
"$bsdtar" -cf "$work/kept.tar" --format=gnutar -X "$work/excludes" @"$work/merged.tar"
inputs=("@$work/kept.tar")
[ ! -s "$work/moded.mtree" ] || inputs+=("@$work/moded.mtree")
"$bsdtar" -cf "$out" --format=gnutar --gzip --options 'gzip:!timestamp' "${inputs[@]}"
