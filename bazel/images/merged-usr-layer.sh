#!/usr/bin/env bash
set -euo pipefail
tar=$1 packages=$2 layer=$3
tops=(bin sbin lib lib32 lib64 libx32)

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

step() {
  local name=$1 what=$2 status=0
  shift 2
  "$@" >"$work/$name.out" 2>"$work/$name.err" || status=$?
  if [ "$status" -ne 0 ]; then
    echo "merged-usr-layer.sh: $what exited $status:" >&2
  elif [ -s "$work/$name.err" ]; then
    echo "merged-usr-layer.sh: $what exited 0 but wrote to stderr, so its result cannot be trusted:" >&2
  else
    return 0
  fi
  cat "$work/$name.err" >&2
  exit 1
}

step names "the names of $packages" "$tar" -tf "$packages"
step duplicates "the search of $packages's names for duplicates" \
  awk '{ name = $0; sub(/^\.\//, "", name); sub(/\/$/, "", name); if (seen[name]++ == 1) print name }' "$work/names.out"
if [ -s "$work/duplicates.out" ]; then
  echo "merged-usr-layer.sh: $packages holds these names more than once, and its listing keeps only one of each:" >&2
  cat "$work/duplicates.out" >&2
  exit 1
fi

step listing "the listing of $packages" \
  "$tar" --format=mtree --options='!all,!use-set,type,mode,uid,gid,link,size,cksum' -cf - "@$packages"
step judge "the check of $packages's listing" awk -v tops="${tops[*]}" -v packages="$packages" -v decisions="$work/decisions" '
  function type(line) { return match(line, / type=[a-z]+/) ? substr(line, RSTART + 6, RLENGTH - 6) : "" }
  function hardlink(line) { return type(line) == "file" && line !~ / cksum=/ }
  /^\.\// { name = $1; $1 = ""; entry[name] = $0 }
  END {
    n = split(tops, names, " ")
    for (i = 1; i <= n; i++) {
      t = names[i]
      top[t] = 1
      usr = "./usr/" t
      if ((usr in entry) && type(entry[usr]) != "dir")
        print "merged-usr-layer.sh: " packages " ships usr/" t ", which would replace the base'"'"'s directory:" entry[usr]
      own = "./" t
      if (!(own in entry) || type(entry[own]) == "dir")
        print t, "move" > decisions
      else if (type(entry[own]) == "link" && index(entry[own] " ", " link=usr/" t " "))
        print t, "drop" > decisions
      else
        print "merged-usr-layer.sh: " packages ": " own entry[own] " is neither a directory nor the base'"'"'s usr/" t " link"
    }
    for (name in entry) {
      rest = substr(name, 3)
      first = rest
      sub(/\/.*/, "", first)
      if (!(first in top) || (rest == first && type(entry[name]) == "link")) continue
      twin = "./usr/" rest
      if (!(twin in entry)) continue
      if (hardlink(entry[name]) || hardlink(entry[twin])) how = "one of them a hard link"
      else if (entry[twin] == entry[name]) continue
      else how = "which differ"
      print "merged-usr-layer.sh: " packages " ships " rest " and usr/" rest ", " how ":" entry[name] " |" entry[twin]
    }
  }' "$work/listing.out"
step sorted "the sort of $packages's findings" sort "$work/judge.out"
if [ -s "$work/sorted.out" ]; then
  cat "$work/sorted.out" >&2
  exit 1
fi

rewrite=(-s '|^\./||S')
while read -r dir verdict; do
  to=""
  if [ "$verdict" = move ]; then
    to="usr/$dir"
  fi
  rewrite+=(-s "|^$dir/\(.*\)$|usr/$dir/\1|S" -s "|^$dir$|$to|S")
done <"$work/decisions"
step rewrite "the rewrite of $packages" "$tar" -cf "$layer" "${rewrite[@]}" "@$packages"

pattern="^([.]/)?($(IFS='|' && echo "${tops[*]}"))(/|$)"
step layer "the names of $layer" "$tar" -tf "$layer"
step found "the search of $layer's names" awk -v pattern="$pattern" '$0 ~ pattern && ++n <= 20' "$work/layer.out"
if [ -s "$work/found.out" ]; then
  echo "merged-usr-layer.sh: $layer holds members outside the base's merged /usr:" >&2
  cat "$work/found.out" >&2
  exit 1
fi
