#!/usr/bin/env bash
set -euo pipefail
tar=$1 packages=$3
read -r -a tops <<<"$2"
shift 3

listing=$("$tar" --format=mtree --options='!all,!use-set,type,mode,uid,gid,link,size,cksum' -cf - "@$packages")
differ=$(printf '%s\n' "$listing" | awk -v tops="${tops[*]}" '
  BEGIN { split(tops, names, " "); for (i in names) top[names[i]] = 1 }
  /^\.\// { name = $1; $1 = ""; entry[name] = $0 }
  END {
    for (name in entry) {
      rest = substr(name, 3)
      first = rest
      sub(/\/.*/, "", first)
      if (!(first in top) || (rest == first && entry[name] ~ / type=link( |$)/)) continue
      twin = "./usr/" rest
      if (!(twin in entry) || entry[twin] == entry[name]) continue
      how = entry[name] ~ / type=file/ && entry[name] !~ / cksum=/ || entry[twin] ~ / type=file/ && entry[twin] !~ / cksum=/ ? "one of them a hard link" : "which differ"
      print rest " and usr/" rest ", " how ":" entry[name] " |" entry[twin]
    }
  }' | sort)
status=0
while IFS= read -r line; do
  [ -n "$line" ] || continue
  echo "merged-usr-check.sh: $packages ships $line" >&2
  status=1
done <<<"$differ"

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
