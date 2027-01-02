unset GIT_DIR GIT_INDEX_FILE; D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; C=$(cat $D/w2c2); E=//packages/envoy; S=$E/internal/dispatch/store
for _ in $(seq 1 240); do grep -aq 'pod .* runs the test\|job ended' $D/f29.out 2>/dev/null && break; sleep 10; done
git --git-dir=$G push --force origin $C:refs/heads/scratch/INFRA-10507-w2-queues 2>&1 | tail -1
bash $D/again.sh w2s bash $D/run4.sh "$C" w2s $S:store_generated_sql_test $S:store_table_classes_test $S:store_one_source_test $S/storetest:storetest_test $E:squawk_migrations $E/cmd/dispatch:dispatch_previous_schema_test $E/internal/dispatch/mergebot:mergebot_test > $D/w2s.sum 2>&1 &
sleep 240
l=(); for i in $(seq 1 30); do [ $i = 23 ] || l+=("$S:store_test_shard_$i"); done
bash $D/again.sh w29 bash $D/run4.sh "$C" w29 "${l[@]}" > $D/w29.sum 2>&1 &
sleep 240
bash $D/again.sh w23 bash $D/run4.sh "$C" w23 "$S:store_test_shard_23" > $D/w23.sum 2>&1
wait; cat $D/w2s.sum $D/w29.sum $D/w23.sum
