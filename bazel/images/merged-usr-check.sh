#!/usr/bin/env bash
set -euo pipefail
tar=$1 packages=$3
read -r -a tops <<<"$2"
shift 3

warnings=$(mktemp)
trap 'rm -f "$warnings"' EXIT
listing=$("$tar" --format=mtree --options='!all,!use-set,type,mode,uid,gid,link,size,cksum' -cf - "@$packages" 2>"$warnings")
if [ -s "$warnings" ]; then
  echo "merged-usr-check.sh: listing $packages warned, so members may be missing from it:" >&2
  cat "$warnings" >&2
  exit 1
fi
differ=$(printf '%s\n' "$listing" | awk -v tops="${tops[*]}" -v packages="$packages" '
  function hardlink(line) { return line ~ / type=file/ && line !~ / cksum=/ }
  BEGIN { split(tops, names, " "); for (i in names) top[names[i]] = 1 }
  /^\.\// { name = $1; $1 = ""; entry[name] = $0 }
  END {
    for (name in entry) {
      rest = substr(name, 3)
      first = rest
      sub(/\/.*/, "", first)
      if (!(first in top) || (rest == first && entry[name] ~ / type=link( |$)/)) continue
      twin = "./usr/" rest
      if (!(twin in entry)) continue
      if (hardlink(entry[name]) || hardlink(entry[twin])) how = "one of them a hard link"
      else if (entry[twin] == entry[name]) continue
      else how = "which differ"
      print "merged-usr-check.sh: " packages " ships " rest " and usr/" rest ", " how ":" entry[name] " |" entry[twin]
    }
  }' | sort)
status=0
if [ -n "$differ" ]; then
  printf '%s\n' "$differ" >&2
  status=1
fi

pattern="^(\./)?($(IFS='|' && echo "${tops[*]}"))(/|$)"
for layer in "$@"; do
  listing=$("$tar" -tf "$layer")
  found=$(printf '%s\n' "$listing" | { grep -E "$pattern" || [ $? -eq 1 ]; })
  if [ -n "$found" ]; then
    echo "merged-usr-check.sh: $layer holds members outside the base's merged /usr:" >&2
    printf '%s\n' "$found" | head -20 >&2
    status=1
  fi
done
exit "$status"
