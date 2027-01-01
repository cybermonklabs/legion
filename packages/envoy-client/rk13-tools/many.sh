#!/usr/bin/env bash
# many.sh <first seed> <workers> <seconds>
for n in $(seq 1 "$2"); do bun rk13-tools/collect.ts $(($1 * 1000 + n * 7)) "$3" > "/tmp/c-$n.txt" & done; wait
cat /tmp/c-*.txt | grep '^FIND' | sed 's/^FIND [0-9]* //' | sort | uniq -c | sort -k2
cat /tmp/c-*.txt | awk '/^PLAYS/ {p += $2; f += $4} END {print "PLAYS", p, "FINDS", f}'
