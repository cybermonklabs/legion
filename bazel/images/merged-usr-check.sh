#!/usr/bin/env bash
set -euo pipefail
tar=$1 packages=$3
read -r -a tops <<<"$2"
shift 3

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
"$tar" -xf "$packages" -C "$work"
status=0
for top in "${tops[@]}"; do
  [ -d "$work/$top" ] && [ ! -L "$work/$top" ] || continue
  while IFS= read -r -d '' path; do
    name=${path#"$work/"}
    twin="$work/usr/$name"
    [ -e "$twin" ] || [ -L "$twin" ] || continue
    if [ -L "$path" ] || [ -L "$twin" ]; then
      { [ -L "$path" ] && [ -L "$twin" ] && [ "$(readlink "$path")" = "$(readlink "$twin")" ]; } && continue
    elif [ -d "$path" ] || [ -d "$twin" ]; then
      { [ -d "$path" ] && [ -d "$twin" ]; } && continue
    elif cmp -s "$path" "$twin"; then
      continue
    fi
    echo "merged-usr-check.sh: $packages ships $name and usr/$name, which differ" >&2
    status=1
  done < <(find "$work/$top" -mindepth 1 -print0)
done

pattern="^(\./)?($(IFS='|' && echo "${tops[*]}"))(/|$)"
for layer in "$@"; do
  listing=$("$tar" -tf "$layer")
  found=$(printf '%s\n' "$listing" | grep -E "$pattern" || true)
  if [ -n "$found" ]; then
    echo "merged-usr-check.sh: $layer holds members outside the base's merged /usr:" >&2
    printf '%s\n' "$found" | head -20 >&2
    status=1
  fi
done
exit "$status"
