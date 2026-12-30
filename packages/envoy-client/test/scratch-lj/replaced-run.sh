P=$PWD; O=/tmp/lj; mkdir -p $O
echo "== the committed test"; bun test ./src/__tests__/native-list-random.test.ts 2>&1 | grep -E "^ *[0-9]+ (pass|fail)|^\(fail\)|^Ran"
echo "== biome"; timeout 200 ../../node_modules/@biomejs/biome/bin/biome check --diagnostic-level=warn --max-diagnostics=none test/native/list-order*.ts src/__tests__/native-list-random.test.ts 2>&1 | tail -20; echo "biome status ${PIPESTATUS[0]}"
echo "== types, without my temporary files"; mv test/scratch-lj /tmp/scratch-lj; bun run typecheck; echo "types status $?"; mv /tmp/scratch-lj test/scratch-lj
k=0; while read -r seed steps; do k=$((k+1)); bun test/scratch-lj/replaced.ts $P $seed $steps 180 > $O/r$(printf %02d $k).txt 2>&1 & done <<'S'
1 40
10000 80
20000 160
530000000 40
533000000 40
536000000 80
539000000 80
542000000 80
545000000 160
548000000 160
551000000 160
554000000 25
S
wait; cat $O/r*.txt
