#!/usr/bin/env bash
set -euo pipefail
tar=$1 packages=$2 layer=$3
read -r -a tops <<<"$4"
if [ "${#tops[@]}" -eq 0 ]; then
  echo "merged-usr-layer.sh: no top-level names to move" >&2
  exit 1
fi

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
step twins "the comparison of $packages's twins" awk -v tops="${tops[*]}" -v packages="$packages" '
  function hardlink(line) { return line ~ / type=file/ && line !~ / cksum=/ }
  BEGIN { split(tops, names, " "); for (i in names) top[names[i]] = 1 }
  /^\.\// { name = $1; $1 = ""; entry[name] = $0 }
  END {
    for (name in entry) {
      rest = substr(name, 3)
      first = rest
      sub(/\/.*/, "", first)
      if (rest ~ /^usr\// && (substr(rest, 5) in top) && entry[name] !~ / type=dir( |$)/)
        print "merged-usr-layer.sh: " packages " ships " rest ", which would replace the base'"'"'s directory:" entry[name]
      if (!(first in top) || (rest == first && entry[name] ~ / type=link( |$)/)) continue
      twin = "./usr/" rest
      if (!(twin in entry)) continue
      if (hardlink(entry[name]) || hardlink(entry[twin])) how = "one of them a hard link"
      else if (entry[twin] == entry[name]) continue
      else how = "which differ"
      print "merged-usr-layer.sh: " packages " ships " rest " and usr/" rest ", " how ":" entry[name] " |" entry[twin]
    }
  }' "$work/listing.out"
step sorted "the sort of $packages's findings" sort "$work/twins.out"
if [ -s "$work/sorted.out" ]; then
  cat "$work/sorted.out" >&2
  exit 1
fi

rewrite=()
for dir in "${tops[@]}"; do
  step top "the search of $packages's listing for ./$dir" awk -v name="./$dir" '$1 == name' "$work/listing.out"
  top=$(<"$work/top.out")
  if [ -z "$top" ] || [[ "$top" == *" type=dir"* ]]; then
    to="\1usr/$dir"
  elif [[ "$top" == *" type=link"* && "$top " == *" link=usr/$dir "* ]]; then
    to=""
  else
    echo "merged-usr-layer.sh: $packages: $top is neither a directory nor the base's usr/$dir link" >&2
    exit 1
  fi
  rewrite+=(-s "|^\(\./\)\{0,1\}$dir/|\1usr/$dir/|S" -s "|^\(\./\)\{0,1\}$dir$|$to|S")
done
step rewrite "the rewrite of $packages" "$tar" -cf "$layer" "${rewrite[@]}" "@$packages"

pattern="^([.]/)?($(IFS='|' && echo "${tops[*]}"))(/|$)"
step layer "the names of $layer" "$tar" -tf "$layer"
step found "the search of $layer's names" awk -v pattern="$pattern" '$0 ~ pattern' "$work/layer.out"
if [ -s "$work/found.out" ]; then
  step first "the first lines of $layer's report" sed -n 1,20p "$work/found.out"
  echo "merged-usr-layer.sh: $layer holds members outside the base's merged /usr:" >&2
  cat "$work/first.out" >&2
  exit 1
fi
