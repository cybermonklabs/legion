P=$PWD; O=/tmp/lj; mkdir -p $O
rm -rf /tmp/hold; mkdir /tmp/hold; 
i=0; for p in "" "gone elsewhere is silent" "back is silent, no answers" "mark and list are dropped"; do i=$((i+1))
  for w in before-split native; do bun test/scratch-lj/record.ts $P/test/$w $O/$w-$i.txt "$p" > $O/$w-$i.say 2>&1 & done; done; wait
for i in 1 2 3 4; do cat $O/before-split-$i.say $O/native-$i.say; cmp $O/before-split-$i.txt $O/native-$i.txt && echo "   same, byte by byte"; done
bun test ./src/__tests__/native-list-random.test.ts 2>&1 | tail -6
k=0; for s in 40 80 160 40 80 160 40 80 160 80 160 160; do k=$((k+1)); bun test/scratch-lj/play.ts $P/test/native $((200000000 + k * 10000000)) 9000000 $s 240 4 > $O/wide-$k.txt 2>&1 & done; wait
cat $O/wide-*.txt
