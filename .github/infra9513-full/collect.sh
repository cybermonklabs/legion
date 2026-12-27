#!/usr/bin/env bash
set -uo pipefail
part=${1:?usage: collect.sh suite|others|controls OUTPUT_DIRECTORY}
out=$(realpath "${2:?usage: collect.sh suite|others|controls OUTPUT_DIRECTORY}") || exit $?
packet=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit $?
arm=$out/$part
[[ $part == controls ]] && exit 0
logs=$(cat "$arm/testlogs-path.txt") || exit $?
if [[ $part == suite ]]; then
  python3 "$packet/collect.py" "$logs" "$arm" "$packet"
  code=$?
else
  code=0
  while IFS= read -r label; do
    path=${label#//}
    path=${path/://}
    path=${path#/}
    mkdir -p "$arm/reports/$path"
    cp "$logs/$path/test.log" "$arm/reports/$path/" || code=70
    cp "$logs/$path/test.xml" "$arm/reports/$path/" 2> /dev/null || printf '%s\n' "$label" >> "$arm/without-xml.txt"
  done < "$arm/labels.txt"
fi
printf 'collector=%s\n' "$code" | tee -a "$out/steps.txt"
exit "$code"
