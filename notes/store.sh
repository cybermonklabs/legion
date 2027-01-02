#!/usr/bin/env bash
# usage: store.sh <commit>; waits for the commit on the pull request's branch, then runs store_test: 29 parts, then part 23 alone.
unset GIT_DIR GIT_INDEX_FILE
C=$1; D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; S=//packages/envoy/internal/dispatch/store:store_test_shard_
for _ in $(seq 1 20); do [ "$(git --git-dir=$G ls-remote origin refs/heads/legion/INFRA-10507.floor-drops | cut -f1)" = "$C" ] && break; sleep 15; done
l=(); for i in $(seq 1 30); do [ $i = 23 ] || l+=("$S$i"); done
bash $D/again.sh st29 bash $D/run4.sh "$C" st29 "${l[@]}" > $D/st29.sum 2>&1 &
sleep 240
bash $D/again.sh st23 bash $D/run4.sh "$C" st23 "${S}23" > $D/st23.sum 2>&1
wait; cat $D/st29.sum $D/st23.sum
