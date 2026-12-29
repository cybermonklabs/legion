#!/usr/bin/env bash
# run.sh <name>=<root of a tree>...: runs each test of tests.txt in a process of its own in both trees and compares the failing subtests and their messages.
set -uo pipefail
top=$PWD; work=$(mktemp -d); names=()
one() { cd "$1" || exit 1; timeout -k 10 900 "$2/daemon.test" -test.run "^$3\$" -test.count 1 -test.v -test.timeout 14m >"$2/$3.log" 2>&1; echo "$3 exit=$?" ; }
export -f one
for side in "$@"; do
  name=${side%%=*}; root=${side#*=}; names+=("$name"); out=$work/$name; mkdir -p "$out"
  (cd "$root/packages/daemon" && go test -c -o "$out/daemon.test" ./internal/daemon) || { echo "SIDE_END $name does not compile"; exit 1; }
  xargs -a "$top/harness/tests.txt" -P 6 -I{} bash -c 'one "$@"' _ "$root/packages/daemon/internal/daemon" "$out" {} >/dev/null
  for t in $(cat "$top/harness/tests.txt"); do grep -aoE '^ *--- FAIL: [^ ]+' "$out/$t.log" | awk '{print $3}'; grep -aq '^panic: ' "$out/$t.log" && echo "$t PANIC"; done | sort -u >"$work/$name.fails"
  echo "SIDE_END $name failing=$(wc -l <"$work/$name.fails")"
done
a=${names[0]}; b=${names[1]}
comm -23 "$work/$a.fails" "$work/$b.fails" | sed "s/^/ONLY_$a /"; comm -13 "$work/$a.fails" "$work/$b.fails" | sed "s/^/ONLY_$b /"
for t in $(cat "$top/harness/tests.txt"); do for n in "$a" "$b"; do echo "WHY $n $t"; grep -av ' INFO \| WARN \| ERROR ' "$work/$n/$t.log" | grep -a '_test\.go:[0-9]*:\|^panic' | sed -E 's/0x[0-9a-f]+/0x/g; s/[0-9]+(\.[0-9]+)?m?s\b/T/g' | cut -c1-220 | sort | uniq -c | head -12; done; done
echo SUBS_END
