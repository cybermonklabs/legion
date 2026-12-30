P=$PWD; O=/tmp/lj; mkdir -p $O; T=./src/__tests__/scratch-planted.test.ts
echo "== the committed test, three times"; for i in 1 2 3; do bun test ./src/__tests__/native-list-random.test.ts 2>&1 | grep -E "^ *[0-9]+ (pass|fail)|^Ran|^\(fail\)" | tr '\n' ' '; echo; done
echo "== on the library 97cb4b3a"; bun test ./src/__tests__/scratch-old.test.ts 2>&1 | grep -E "^ *[0-9]+ (pass|fail)|^\(fail\)"
echo "== the refusal swallowed in list-answer.ts"; bun test ./src/__tests__/scratch-swallow.test.ts 2>&1 | grep -E "^ *[0-9]+ (pass|fail)|^\(fail\)"
echo "== types, without my temporary files"; mkdir -p /tmp/away/src /tmp/away/test; mv test/planted test/old-lib test/swallow test/scratch-lj /tmp/away/test/; mv src/native-old src/native-swallow src/__tests__/scratch-*.test.ts /tmp/away/src/; bun run typecheck; echo "types status $?"; mv /tmp/away/test/* test/; mv /tmp/away/src/native-old /tmp/away/src/native-swallow src/; mv /tmp/away/src/*.ts src/__tests__/
echo "== planted"; i=0
while IFS= read -r one; do i=$((i+1)); (PLANT="$one" timeout 120 bun test --preload ./test/scratch-lj/plant.ts $T > $O/p$i.txt 2>&1; printf '%-56s %s random, %s named, %s\n' "${one:-nothing planted}" "$(grep -c '^(fail) rules 6' $O/p$i.txt)" "$(grep -c '^(fail) rules 7, 9' $O/p$i.txt)" "$(grep -E '^ *[0-9]+ (pass|fail)' $O/p$i.txt | tr -s ' \n' ' ')" > $O/r$(printf %02d $i)) & [ $((i % 12)) = 0 ] && wait; done < test/scratch-lj/plants.txt; wait; cat $O/r*
echo "== biome"; timeout 200 ../../node_modules/@biomejs/biome/bin/biome check --diagnostic-level=warn --max-diagnostics=none test/native/list-order*.ts src/__tests__/native-list-random.test.ts 2>&1 | tail -40; echo "biome status ${PIPESTATUS[0]}"
echo "== the log and the finds of the wide run"; bun test/scratch-lj/replay.ts $PWD test/scratch-lj/wide-list.txt; bun test/scratch-lj/three.ts $PWD test/scratch-lj/split.txt
echo "== the finds of the wide runs"; bun test/scratch-lj/finds.ts $PWD test/scratch-lj/finds-main.txt
echo "== wide"; P=$PWD
k=0; while read -r seed steps; do k=$((k+1)); bun test/scratch-lj/replaced.ts $P $seed $steps 240 > $O/r$(printf %02d $k).txt 2>&1 & done <<'S'
560000000 25
563000000 25
566000000 40
569000000 40
572000000 40
575000000 40
578000000 80
581000000 80
584000000 80
587000000 80
590000000 160
593000000 160
596000000 160
S
wait; cat $O/r*.txt
