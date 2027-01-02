#!/usr/bin/env bash
# usage: z15.sh; the released-server tests at the next head, started before the run of the deletions; returns once its job runs
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
Z=$(cat $D/pr15); rm -f $D/z15.{out,log,sum}; there $Z scratch/INFRA-10507-proof-next
( for try in 1 2 3; do "$LEGION_REMOTE_TEST" --ref $Z --out $D/z15.log --two-builds-previous legion-envoy-v103.0.1 --bazel $E/cmd/dispatch:zz_floor_drops_test --bazel $E/cmd/dispatch:zz_key_fill_test > $D/z15.out 2>&1; echo "z15 exit $?" >> $D/z15.out; grep -aqE 'refused the Job|cannot fetch commit' $D/z15.out || break; sleep 30; done
  { grep -aoh '2027[^/ ]*-[0-9a-f]\{12\}-[0-9a-f]\{4\}' $D/z15.out | tail -1; tr -d '\026' < $D/z15.log | grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)|^ *--- (FAIL|PASS): |cap [0-9]+ s|the longest took|dropped events_repo_project|the log of the' | sed 's/  */ /g' | cut -c1-330 | sort | uniq -c | head -40; } > $D/z15.tmp 2>&1; mv $D/z15.tmp $D/z15.sum ) > /dev/null 2>&1 &
started z15
