#!/bin/bash
ref=$1 name=$2; args=()
while read -r l; do [ -n "$l" ] && args+=(--bazel "$l"); done < "$TMPDIR/labels.txt"
"$LEGION_REMOTE_TEST" --ref "$ref" "${args[@]}" --out "$TMPDIR/$name.log" > "$TMPDIR/$name.out" 2>&1
echo "exit $?"
grep -oE 'run [0-9TZ]+-[0-9a-f]+-[0-9a-f]+' "$TMPDIR/$name.log" | sort -u | head -1
grep -E '^//.* (FAILED|TIMEOUT|FLAKY|NO STATUS|PASSED)' "$TMPDIR/$name.log" | sort -u | awk '{c[$2]++; if ($2!="PASSED") print} END {for (k in c) print k, c[k]}'
grep -E '^ *--- FAIL|Executed [0-9]+ out of' "$TMPDIR/$name.log" | sort -u | cut -c1-200 | head -40
