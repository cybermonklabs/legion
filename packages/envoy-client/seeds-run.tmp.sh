# seeds-run.tmp.sh FROM COUNT : 7 parts of COUNT seeds in each mode, then the planted faults
for mode in fanout-events public; do for part in 0 1 2 3 4 5 6; do
  bun seeds-wide.tmp.ts $(($1 + part * $2)) $2 $mode 1200000 > /tmp/wide-$mode-$part.txt 2>&1 &
done; done; wait
cat /tmp/wide-*.txt | grep -v '^played' | cut -c1-1200 | head -400
cat /tmp/wide-*.txt | grep '^played'
bun seeds-plants.tmp.ts
