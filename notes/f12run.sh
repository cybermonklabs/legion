unset GIT_DIR GIT_INDEX_FILE; D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; C=$(cat $D/fin12); S=//packages/envoy/internal/dispatch/store:store_test_shard_
git --git-dir=$G push origin $C:refs/heads/scratch/INFRA-10507-floor-drops-merge-8 2>&1 | tail -1
# the lock rule goes first: three teams wait for it
for _ in $(seq 1 120); do grep -aq 'runs the test\|job ended' $D/lk4.out 2>/dev/null && break; sleep 10; done
l=(); for i in $(seq 1 30); do [ $i = 23 ] || l+=("$S$i"); done
bash $D/again.sh f29 bash $D/run4.sh "$C" f29 "${l[@]}" > $D/f29.sum 2>&1 &
sleep 240
bash $D/again.sh f23 bash $D/run4.sh "$C" f23 "${S}23" > $D/f23.sum 2>&1
wait; cat $D/f29.sum $D/f23.sum
