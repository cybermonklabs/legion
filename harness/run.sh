#!/usr/bin/env bash
# run.sh <name>=<root of a tree> <name>=<root of a tree>: runs the whole packages in both trees and prints the tests, subtests included, that fail in one alone.
set -uo pipefail
work=$(mktemp -d); names=()
for side in "$@"; do
  name=${side%%=*}; root=${side#*=}; names+=("$name")
  for p in record workflow admit store; do
    (cd "$root/packages/daemon" && go test "./internal/$p/..." -count 1 -v -timeout 40m) >"$work/$name.$p.log" 2>&1; status=$?
    { grep -aoE '^ *--- FAIL: [^ ]+' "$work/$name.$p.log" | awk '{print $3}'; grep -a '^panic: ' "$work/$name.$p.log"; } | sort -u >"$work/$name.$p"
    echo "SIDE_END $name $p exit=$status pass=$(grep -acE '^ *--- PASS' "$work/$name.$p.log") failing=$(wc -l <"$work/$name.$p") $(grep -a '^FAIL.*build failed\|^panic' "$work/$name.$p.log" | head -2)"
  done
done
a=${names[0]}; b=${names[1]}
for p in record workflow admit store; do
  comm -23 "$work/$a.$p" "$work/$b.$p" | sed "s/^/ONLY_$a $p /"; comm -13 "$work/$a.$p" "$work/$b.$p" | sed "s/^/ONLY_$b $p /"
  for t in $(comm -3 "$work/$a.$p" "$work/$b.$p" | awk '{print $1}' | cut -d/ -f1 | sort -u); do for n in "$a" "$b"; do echo "WHY $n $t"; grep -av ' INFO \| WARN \| ERROR ' "$work/$n.$p.log" | grep -a -A12 -- "--- FAIL: $t" | grep -a '_test\.go:' | head -8 | cut -c1-300; done; done
done
echo PKGS_END
