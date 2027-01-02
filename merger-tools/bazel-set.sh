#!/bin/bash
# usage: bazel-set.sh <dir with label files> <commit on origin>
set -u; D=$1; R=$2; export LEGION_REMOTE_TEST_MIRROR=$TMPDIR/merger-mirror/legion.git; mkdir -p $TMPDIR/merger-mirror
launch(){ ( setsid nohup "$LEGION_REMOTE_TEST" --ref "$R" "${a[@]}" --out "$D/$j.log" > "$D/$j.stdout" 2>&1 < /dev/null; echo "exit=$?" > "$D/$j.exit" ) & pids+=($!); }
pids=()
for t in "$D"/*.txt; do j=$(basename "$t" .txt); a=(); while read -r l; do [ -n "$l" ] && a+=(--bazel "$l"); done < "$t"
  [ -e "${t%.txt}.args" ] && mapfile -t a < "${t%.txt}.args"
  for try in 1 2 3; do launch
    until grep -qE 'placed the Job|the manager .* holds the Job|following the log' "$D/$j.stdout" 2>/dev/null || [ -e "$D/$j.exit" ]; do sleep 2; done
    if [ -e "$D/$j.exit" ] && grep -qE 'TLS handshake timeout|connection reset|i/o timeout' "$D/$j.stdout"; then echo "$j: the launcher lost the network, try $try"; mv "$D/$j.stdout" "$D/$j.stdout.$try"; rm -f "$D/$j.exit"; else break; fi
  done
done
wait "${pids[@]}"; date -u +%TZ
for t in "$D"/*.txt; do j=$(basename "$t" .txt); echo "######## $j $(cat $D/$j.exit) $(grep -acE '^//.* PASSED' $D/$j.log) of $(grep -c . $t) passed $(grep -aohE '202[67][0-9]{4}T[0-9]+Z-[0-9a-f]+-[0-9a-f]+' $D/$j.stdout | head -1)"
  tr -d '\026' < $D/$j.log | grep -aE '^//.*(FAILED|TIMEOUT|NO STATUS|FLAKY)|^ERROR|^\s*--- FAIL|build did not complete|^VET|^BUILD|^TREE|\.go:[0-9]+:[0-9]+: ' | cut -c1-320 | sort -u | head -40; done
