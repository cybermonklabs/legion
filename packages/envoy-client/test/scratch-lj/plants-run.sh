P=$PWD; O=/tmp/lj; mkdir -p $O; T=./src/__tests__/scratch-planted.test.ts
echo "== the committed test, three times"; for i in 1 2 3; do bun test ./src/__tests__/native-list-random.test.ts 2>&1 | grep -E "^ *[0-9]+ (pass|fail)|^Ran|^\(fail\)" | tr '\n' ' '; echo; done
echo "== on the library cb59f16c"; bun test ./src/__tests__/scratch-old.test.ts 2>&1 | grep -E "^ *[0-9]+ (pass|fail)|^\(fail\)"
echo "== types"; bun run typecheck 2>&1 | grep -v "scratch-\|before-split\|planted" | tail -8
echo "== planted"; i=0
while IFS= read -r one; do i=$((i+1)); (PLANT="$one" timeout 120 bun test --preload ./test/scratch-lj/plant.ts $T > $O/p$i.txt 2>&1; printf '%-56s %s random, %s named, %s\n' "${one:-nothing planted}" "$(grep -c '^(fail) rules 6' $O/p$i.txt)" "$(grep -c '^(fail) rules 7, 9' $O/p$i.txt)" "$(grep -E '^ *[0-9]+ (pass|fail)' $O/p$i.txt | tr -s ' \n' ' ')" > $O/r$(printf %02d $i)) & [ $((i % 12)) = 0 ] && wait; done < test/scratch-lj/plants.txt; wait; cat $O/r*
echo "== biome"; timeout 200 ../../node_modules/@biomejs/biome/bin/biome check --diagnostic-level=warn --max-diagnostics=none test/native/list-order*.ts src/__tests__/native-list-random.test.ts 2>&1 | tail -40; echo "biome status ${PIPESTATUS[0]}"
echo "== the wide run"; P=$PWD
k=0; for s in 40 80 160 40 80 160 40 80 160 80 160 160; do k=$((k+1)); bun test/scratch-lj/play.ts $P/test/native $((400000000 + k * 10000000)) 9000000 $s 240 4 > $O/wide-$k.txt 2>&1 & done; wait
cat $O/wide-*.txt
