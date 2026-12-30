P=$PWD; O=/tmp/lj; mkdir -p $O; k=0
while read -r h seed s; do k=$((k+1)); bun test/scratch-lj/stories.ts $P/test/old-$h $h $seed $s 480 > $O/s$(printf %02d $k).txt 2>&1 & done <<'S'
first 1 40
first 101000000 12
first 102000000 25
second 1 40
second 103000000 12
second 105000000 16
second 107000000 20
second 109000000 25
second 111000000 25
second 113000000 30
second 115000000 30
second 117000000 40
second 119000000 40
second 121000000 80
S
wait; cat $O/s*.txt
