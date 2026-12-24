#!/bin/sh
# mkfix.sh RAW OUT HEADER...
# Writes OUT as {"status","headers":{kept headers},"body"} from RAW.headers and RAW.body
# (scratch files of one curl -D/-o capture). Only the named headers are kept, in the
# capitalization given. A JSON body is kept as JSON, compacted; an empty body is left out.
raw=$1; out=$2; shift 2
status=$(head -1 "$raw.headers" | tr -d '\r' | awk '{print $2}')
hdrs='{}'
for h in "$@"; do
  v=$(tr -d '\r' < "$raw.headers" | awk -v h="$h" 'BEGIN{IGNORECASE=1} { split($0, a, ": "); if (tolower(a[1]) == tolower(h)) { sub(/^[^:]*: /, ""); print; exit } }')
  [ -n "$v" ] && hdrs=$(printf '%s' "$hdrs" | jq -c --arg k "$h" --arg v "$v" '. + {($k): $v}')
done
if [ -s "$raw.body" ] && jq -e . "$raw.body" >/dev/null 2>&1; then
  jq -n --argjson s "$status" --argjson h "$hdrs" --slurpfile b "$raw.body" '{status: $s, headers: $h, body: $b[0]}' > "$out"
elif [ -s "$raw.body" ]; then
  jq -n --argjson s "$status" --argjson h "$hdrs" --rawfile b "$raw.body" '{status: $s, headers: $h, body: $b}' > "$out"
else
  jq -n --argjson s "$status" --argjson h "$hdrs" '{status: $s, headers: $h}' > "$out"
fi
