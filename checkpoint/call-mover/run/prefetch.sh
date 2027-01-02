#!/usr/bin/env bash
# prefetch.sh <commit or tree>...: fetches in ONE request every file content of these trees that the partial clone lacks
set -u; cd "$TMPDIR/c/broadcasts" || exit 1
for t in "$@"; do git rev-list --objects --missing=print --no-walk "$t^{tree}" 2>/dev/null; done | sed -n 's/^?//p' | sort -u > "$TMPDIR/prefetch.$$"
n=$(wc -l < "$TMPDIR/prefetch.$$"); echo "missing $n"
[ "$n" -gt 0 ] && git -c fetch.negotiationAlgorithm=noop fetch -q origin --no-tags --no-write-fetch-head --recurse-submodules=no --filter=blob:none --stdin < "$TMPDIR/prefetch.$$"; echo "fetch rc $?"
[ "$n" -gt 0 ] && git multi-pack-index write --no-progress 2>/dev/null
rm -f "$TMPDIR/prefetch.$$"; date -u +%T
