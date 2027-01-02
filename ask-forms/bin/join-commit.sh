#!/usr/bin/env bash
# join-commit.sh <merged tree> <head> <group> <overlay> <message file>: the solved join as a commit, in small git steps
set -euo pipefail
cd "$LEGION_WORKSPACE"; T=$1 H=$2 G=$3 W=$4
export GIT_INDEX_FILE="$TMPDIR/af60/index.join"; rm -f "$GIT_INDEX_FILE" "$GIT_INDEX_FILE.lock"
try() { local n; for n in 1 2 3 4; do "$@" && return 0; echo "again ($n): $1 $2" >&2; rm -f "$GIT_INDEX_FILE.lock"; sleep 4; done; return 1; }
try git read-tree "$T"
git ls-files -- packages/envoy/internal/dispatch/store/migrations | grep -E '/2027010205341[789]_' | while read -r p; do try git update-index --force-remove "$p"; done
(cd "$W"; find . -type f -printf '%P\n' | sort) | while read -r p; do
  m=$(git ls-tree "$T" -- "$p" | cut -d' ' -f1); h=$(try git hash-object -w --no-filters "$W/$p")
  [ "$h" = "$(git ls-tree "$T" -- "$p" | cut -f1 | cut -d' ' -f3)" ] || { try git update-index --add --cacheinfo "${m:-100644},$h,$p"; echo "set $p"; }
done
N=$(try git write-tree); C=$(git commit-tree "$N" -p "$H" -p "$G" -F "$5"); echo "$C" > "$TMPDIR/af60/join-commit"; echo "join $C"
