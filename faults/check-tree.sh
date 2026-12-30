#!/usr/bin/env bash
clone=$1
head=$2
tree=$3
differ=0
seen=0
while read -r _ _ blob path; do
  [ -L "$tree/$path" ] && continue
  seen=$((seen + 1))
  if [ "$(git -C "$clone" hash-object --no-filters "$tree/$path" 2>/dev/null)" != "$blob" ]; then
    echo "differs: $path"
    differ=$((differ + 1))
  fi
done < <(git -C "$clone" ls-tree -r "$head" -- packages/envoy-client/src packages/envoy-client/test)
echo "$seen files compared with $head, $differ differ"
[ "$seen" -gt 0 ] && [ "$differ" -eq 0 ]
