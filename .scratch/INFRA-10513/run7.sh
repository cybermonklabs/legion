# usage: run7.sh <commit> [part...]: the reached targets, a Job for each part
cd $TMPDIR/rt5; D=//packages/envoy/internal/dispatch; S=$D/store; REF=$1; h=${REF:0:8}; shift
one() { n=$1; shift; a=(); for l in "$@"; do a+=(--bazel "$l"); done
  "$LEGION_REMOTE_TEST" --ref $REF "${a[@]}" --deadline 5400 --out $TMPDIR/rt5/$n.log > $n.out 2>&1; x=$?
  { echo "== $n exit $x $(grep -oE 'job builds/[a-z0-9-]+' $n.out | tail -1)"; grep -aE "^(\S+Z )?//.* (PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)" $n.log | sed -E 's/^[0-9TZ:.-]+ //; s/  */ /g' | sort -u; } > $n.sum; }
part() { case $1 in
  s1) one $h-s1 $(seq -f "$S:store_test_shard_%g" 1 15);;
  s2) one $h-s2 $(seq -f "$S:store_test_shard_%g" 16 30);;
  r1) one $h-r1 $S:store_{reads_rest_on,table_classes,one_source,calibration,migration_files,generated_sql,bm25_ranker,builtin_ranker}_test $S/storetest:storetest_test;;
  r2) one $h-r2 $D/api/tests/search:search_test;;
  r3) one $h-r3 $D/api/tests/inbox:inbox_test $D/api/tests/sight:sight_test;;
  r4) one $h-r4 $D/embedqueue:embedqueue_test $D/readiness:readiness_test $D/graphcensus:graphcensus_test $D/refs:refs_test $D/api/tests/conversations:conversations_test $D/outbox:outbox_test //:changelog_fragments_test;;
  esac; }
[ $# = 0 ] && set -- s1 s2 r1 r2 r3 r4
for p in "$@"; do part $p & done; wait; for p in "$@"; do cat $h-$p.sum; done
