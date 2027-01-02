#!/usr/bin/env bash
# fetch.sh <name> <work dir>: writes the saved copy to standard output as one tar, each part checked against its sha256 before a byte of it goes on
set -euo pipefail; NAME=$1 W=$2; STORE=${RT_STORE:?no rt-store}; mkdir -p "$W"; "$STORE" get "$NAME/parts.txt" "$W/parts.txt" >&2
read -r word n bytes < <(tail -1 "$W/parts.txt"); [ "$word" = whole ] && [ "$n" = $(($(wc -l < "$W/parts.txt") - 1)) ] || { echo "PROVES NOTHING: $NAME has no whole list of parts" >&2; exit 1; }
head -n -1 "$W/parts.txt" | while read -r p s size; do "$STORE" get "$NAME/$p" "$W/$p" >&2; [ "$(sha256sum < "$W/$p" | cut -c1-64)" = "$s" ] || { echo "PROVES NOTHING: $p is not what was saved" >&2; exit 1; }; cat "$W/$p"; rm -f "$W/$p"; done
