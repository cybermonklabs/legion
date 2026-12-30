P=$PWD; O=/tmp/lj; mkdir -p $O; k=0
for h in first second; do for s in 12 25 40 40 80 80 160; do k=$((k+1)); bun test/scratch-lj/stories.ts $P/test/old-$h $h $((k * 1000000)) $s 200 > $O/s$(printf %02d $k).txt 2>&1 & done; done; wait; cat $O/s*.txt
