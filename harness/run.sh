#!/usr/bin/env bash
# run.sh <name>=<root of a tree>...: compiles the daemon tests of each tree once, runs each test of tests.txt in a process of its own, eight at a time, and prints the tests whose results differ.
set -uo pipefail
top=$PWD; work=$(mktemp -d); names=()
one() {
  local dir=$1 out=$2 t=$3; cd "$dir" || exit 1
  timeout -k 10 900 "$out/daemon.test" -test.run "^$t\$" -test.count 1 -test.v -test.timeout 14m >"$out/$t.log" 2>&1; local s=$?
  if [ $s = 0 ]; then grep -aq '^--- PASS' "$out/$t.log" && echo "$t PASS" || echo "$t NONE"; elif grep -aq '^panic: runtime' "$out/$t.log"; then echo "$t PANIC"; else echo "$t FAIL"; fi
}
export -f one
for side in "$@"; do
  name=${side%%=*}; root=${side#*=}; names+=("$name"); out=$work/$name; mkdir -p "$out"
  (cd "$root/packages/daemon" && go test -c -o "$out/daemon.test" ./internal/daemon) || { echo "SIDE_END $name does not compile"; exit 1; }
  xargs -a "$top/harness/tests.txt" -P 8 -I{} bash -c 'one "$@"' _ "$root/packages/daemon/internal/daemon" "$out" {} | sort >"$work/$name.txt"
  echo "SIDE_END $name $(awk '{print $2}' "$work/$name.txt" | sort | uniq -c | tr '\n' ' ')"
  grep -v ' PASS$' "$work/$name.txt" | sed "s/^/NOTPASS $name /"
done
[ ${#names[@]} = 1 ] && { echo "EACH_END"; exit 0; }
diff "$work/${names[0]}.txt" "$work/${names[1]}.txt" | sed 's/^/DIFFERS /'
for t in $(diff "$work/${names[0]}.txt" "$work/${names[1]}.txt" | grep '^[<>]' | awk '{print $2}' | sort -u; for n in "${names[@]}"; do awk '$2=="PANIC"{print $1}' "$work/$n.txt"; done | sort -u); do
  for n in "${names[@]}"; do echo "TRACE $n $t"; grep -av ' INFO \| WARN ' "$work/$n/$t.log" | grep -a '_test\.go:[0-9]*:\|^panic\|internal/.*\.go:[0-9]' | head -14 | cut -c1-400; done
done
echo "EACH_END"
