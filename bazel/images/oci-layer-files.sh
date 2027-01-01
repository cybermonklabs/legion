#!/usr/bin/env bash
set -euo pipefail
tar=$1 jq=$2 layout=$3 out=$4
shift 4
blob() { printf '%s/blobs/%s/%s\n' "$layout" "${1%%:*}" "${1#*:}"; }

manifest=$("$jq" -er 'if (.manifests | length) == 1 then .manifests[0].digest else error("not a single-platform layout") end' "$layout/index.json")
layer=$(blob "$("$jq" -er 'if (.layers | length) == 1 then .layers[0].digest else error("not a single-layer image") end' "$(blob "$manifest")")")
include=()
for path in "$@"; do include+=(--include "$path"); done
"$tar" --list --file "$layer" "${include[@]}" > /dev/null
"$tar" --create --file "$out" "${include[@]}" "@$layer"
