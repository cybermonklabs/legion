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
#   data tar's ./bin/ entry would replace the base's /bin link. The merged tar holds each path
#   once, as a file system does and as docker load requires of a layer: a path whose first entry is
#   a directory keeps that entry, as dpkg leaves a directory that exists as it is, and any other
#   path its last entry, as dpkg overwrites a file of a package that a later one Replaces.
# - <filters>, the base's dpkg path filters (`path-exclude <glob>` and `path-include <glob>`, the
#   last that matches a path deciding, as dpkg reads them), drop what dpkg would not install; a
#   directory or symlink they drop stays where a path-include's glob up to its first wildcard
#   starts its path, as dpkg keeps it, and a directory stays where an entry under it stays. `-`
#   reads none.
# - <modes> holds `<absolute path>\t<octal mode>` lines, each a mode the layer gives that path in
#   place of its package's, and `<absolute path>\t<octal mode> <uid>:<gid>` lines, each a mode and
#   an owner and group by numeric id; <modes_file>, `-` for none, holds lines of those forms too,
#   and blank ones. The rule checks the lines of <modes> and cannot read <modes_file>, so a line of
#   <modes_file> of another form fails here, naming its number, and a path <modes_file> names twice
#   or <modes> names too fails, naming it. The layer holds each such path once, and a path no kept
#   package holds fails, naming it.
#
# Usage: deb-layer.sh <bsdtar> <index.tsv> <base_status> <filters|-> <modes> <modes_file|-> <out>
set -euo pipefail

bsdtar=$1 index=$2 base_status=$3 filters=$4 modes=$5 modes_file=$6 out=$7
work=$(mktemp -d "${TMPDIR:-/tmp}/deb-layer.XXXXXX")
trap 'rm -rf "$work"' EXIT
fail() {
  echo "deb_layer: $1" >&2
  exit 1
}

# Each moded path, as `<path>\t<value>\t<attribute>`, the attribute that names it.
[ "$modes_file" != - ] || modes_file=/dev/null
awk -F '\t' -v modes="$modes" '
  function refuse(message) {
    print "deb_layer: " message > "/dev/stderr"
    exit 1
  }
  BEGIN {
    while ((getline line < modes) > 0) {
      split(line, fields, "\t")
      ruled[fields[1]] = 1
      print line "\tmodes"
    }
  }
  /^[ \t]*$/ { next }
  !/^\/[^\t]*\t[0-7][0-7][0-7][0-7]?( [0-9]+:[0-9]+)?$/ {
    refuse("modes_file " FILENAME " line " FNR " is \"" $0 "\"; give `<absolute path>\\t<octal mode>`, the mode of three or four digits, or `<absolute path>\\t<octal mode> <uid>:<gid>` with numeric ids")
  }
  $1 in ruled { refuse("modes and modes_file " FILENAME " both name " $1) }
  $1 in line_of { refuse("modes_file " FILENAME " names " $1 " on lines " line_of[$1] " and " FNR) }
  { line_of[$1] = FNR; print $0 "\tmodes_file" }
' "$modes_file" > "$work/modes"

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

# Each package's data tar copied out uncompressed, and each of its entries, in order, as
# `<package>\t<type>\t<name>`, the type the first character of bsdtar -tv's line, which lists the
# tar in the order -t does.
: > "$work/entries"
for i in "${!tars[@]}"; do
  "$bsdtar" -cf "$work/package$i.tar" --format=gnutar "${tars[$i]}"
  "$bsdtar" -tf "$work/package$i.tar" > "$work/package-names"
  "$bsdtar" -tvf "$work/package$i.tar" > "$work/package-listing"
  awk -v package="$i" -v listing="$work/package-listing" '{
    getline line < listing
    print package "\t" substr(line, 1, 1) "\t" $0
  }' "$work/package-names" >> "$work/entries"
done

# drop<package>: the entries of that package that lose their path to another entry, as patterns
# bsdtar's -X reads. An entry's path is the name the rewrites give it, which the awk below gives it
# too, since bsdtar -t applies no -s. The rewrites can give two entries of one package one path
# (./lib/x/ and ./usr/lib/x/), and bsdtar matches -X before it rewrites, so each pattern is ^, the
# entry's name in its package's tar with the pattern characters escaped, and $, which ends the match
# at that name so that a directory's drops nothing under it.
awk -F '\t' -v drops="$work/drop" '
  {
    package[NR] = $1
    type[NR] = $2
    name[NR] = $3
    path = $3
    sub(/\/$/, "", path)
    if (path ~ /^\.\/(bin|sbin|lib|lib32|lib64|libx32)\/./) path = "./usr/" substr(path, 3)
    key[NR] = path
    if (!(path in first)) first[path] = NR
    last[path] = NR
  }
  END {
    for (i = 1; i <= NR; i++) {
      winner = (type[first[key[i]]] == "d") ? first[key[i]] : last[key[i]]
      if (i == winner) continue
      pattern = name[i]
      gsub(/[\\*?[]/, "\\\\&", pattern)
      if (drops package[i] != file) {
        if (file != "") close(file)
        file = drops package[i]
      }
      print "^" pattern "$" > file
    }
  }
' "$work/entries"
packages=()
for i in "${!tars[@]}"; do
  if [ -s "$work/drop$i" ]; then
    "$bsdtar" -cf "$work/kept$i.tar" --format=gnutar -X "$work/drop$i" @"$work/package$i.tar"
    packages+=("@$work/kept$i.tar")
  else
    packages+=("@$work/package$i.tar")
  fi
done
if [ "${#packages[@]}" = 0 ]; then
  "$bsdtar" -cf "$work/merged.tar" --format=gnutar -T /dev/null
else
  "$bsdtar" -cf "$work/merged.tar" --format=gnutar "${rewrites[@]}" "${packages[@]}"
fi
# Each copy is as large as its package's share of the merged tar.
rm -f "$work"/package*.tar "$work"/kept*.tar

# Each entry to drop, as a pattern bsdtar's -X reads: ^ and its name with the pattern characters
# escaped. bsdtar matches an unanchored pattern at the start of any path element (./bin would drop
# ./usr/bin), and a pattern ends at any element (a directory's drops what is under it), so a
# directory is dropped only when nothing under it stays. A moded path's own entry is dropped, its
# pattern ending in $, which ends the match at its name, so that a moded directory keeps what is
# under it; its mtree line below adds it back.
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
cut -f 1 "$work/modes" > "$work/moded"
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
  # A name as a pattern bsdtar -X reads.
  function escaped(name) {
    gsub(/[\\*?[]/, "\\\\&", name)
    return "^" name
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
    is_moded[NR] = (path in override)
    tar_name[NR] = name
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
      if (is_moded[i]) {
        print escaped(tar_name[i]) "$"
        continue
      }
      if (kept[i] || (is_dir[i] && (entry[i] in needed) && entry[i] !~ /^\.\/(bin|sbin|lib|lib32|lib64|libx32)$/)) continue
      print escaped(entry[i])
    }
  }
' "$work/names" > "$work/excludes"

# Each moded path, from an mtree line of the merged tar with the mode replaced, and the uid and gid
# where its line gives an owner, its content the file taken out of that tar. A line with an owner
# has no uname or gname: a line gives ids alone, and an extractor that reads names, as GNU tar run
# as root does, takes a name over its id.
: > "$work/moded.mtree"
if [ -s "$work/modes" ]; then
  echo "#mtree" > "$work/moded.mtree"
  "$bsdtar" -cf "$work/merged.mtree" --format=mtree --options '!all,type,uid,gid,uname,gname,mode,time,link' @"$work/merged.tar"
  mkdir "$work/moded-content"
  while IFS=$'\t' read -r path value attribute; do
    read -r mode owner <<<"$value"
    line=$(awk -v name=".$path" '$1 == name { print; exit }' "$work/merged.mtree")
    [ -n "$line" ] || fail "$attribute names $path, which no package of the layer holds"
    "$bsdtar" -xf "$work/merged.tar" -C "$work/moded-content" ".$path"
    awk -v mode="$mode" -v owner="$owner" -v contents="$work/moded-content$path" '{
      split(owner, ids, ":")
      out = $1
      for (i = 2; i <= NF; i++) {
        if ($i ~ /^mode=/) $i = "mode=" mode
        else if (owner != "" && $i ~ /^uid=/) $i = "uid=" ids[1]
        else if (owner != "" && $i ~ /^gid=/) $i = "gid=" ids[2]
        else if (owner != "" && $i ~ /^[ug]name=/) continue
        out = out " " $i
      }
      print out " contents=" contents
    }' <<<"$line" >> "$work/moded.mtree"
  done < "$work/modes"
fi

# The excludes read the merged tar alone: a moded path is one of them, and its mtree line adds it
# back.
"$bsdtar" -cf "$work/kept.tar" --format=gnutar -X "$work/excludes" @"$work/merged.tar"
inputs=("@$work/kept.tar")
[ ! -s "$work/moded.mtree" ] || inputs+=("@$work/moded.mtree")
"$bsdtar" -cf "$out" --format=gnutar --gzip --options 'gzip:!timestamp' "${inputs[@]}"
