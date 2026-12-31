#!/usr/bin/env bash
set -euo pipefail

[[ $# -eq 1 ]] || { echo 'usage: release-legion-cli-notes.sh <assets dir>' >&2; exit 2; }
assets=$1
list=.github/legion-cli.json
fail() { echo "release-legion-cli-notes.sh: $*" >&2; exit 1; }

listed=$(jq -r '.binaries | keys[]' "$list" | LC_ALL=C sort)
[[ -n $listed ]] || fail "$list lists no binary"
mapfile -t targets < <(jq -r '.targets | keys[] | sub("/"; "-")' "$list")
archives=()
for target in "${targets[@]}"; do
  [[ -f $assets/legion-cli-$target.tar.gz ]] && archives+=("$assets/legion-cli-$target.tar.gz")
done
(( ${#archives[@]} == ${#targets[@]} )) || fail "$assets holds ${#archives[@]} of the ${#targets[@]} archives $list names"
for archive in "${archives[@]}"; do
  shipped=$(tar -tzf "$archive" | sed -n 's|^legion-cli/bin/\([^/][^/]*\)$|\1|p' | LC_ALL=C sort)
  [[ $shipped == "$listed" ]] ||
    fail "${archive##*/} ships $(paste -sd' ' <<< "$shipped"), and $list lists $(paste -sd' ' <<< "$listed")"
done
printf '### Binaries\n\nEach archive of this release holds these programs:\n\n'
while IFS= read -r name; do printf -- '- `%s`\n' "$name"; done <<< "$listed"
