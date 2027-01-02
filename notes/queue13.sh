#!/usr/bin/env bash
# usage: queue13.sh; what each step of the key fill locks and names, in the floor, in production and on main
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd /legion/workspaces/cybermonklabs/legion/infra-10507
for n in floor prod main; do there $(cat $D/fed_$n) scratch/INFRA-10507-fed-by-$n; done
for n in floor prod main; do rm -f $D/fb_$n.{out,log,sum}
 ( for try in 1 2 3; do "$LEGION_REMOTE_TEST" --ref $(cat $D/fed_$n) --out $D/fb_$n.log --bazel $S:zz_fed_by_test --test-arg -test.v > $D/fb_$n.out 2>&1; grep -aqE 'refused the Job|cannot fetch commit' $D/fb_$n.out || break; sleep 20; done; grep -aoE 'ZZSTEPS? .*' $D/fb_$n.log | wc -l > $D/fb_$n.sum ) &
 started fb_$n; done
wait; for n in floor prod main; do echo "$n: $(cat $D/fb_$n.sum) lines; $(grep -aoh '2027[^/ ]*-[0-9a-f]\{12\}-[0-9a-f]\{4\}' $D/fb_$n.out | tail -1)"; grep -aE '^//.*(PASSED|FAILED|TIMEOUT|BUILD)' $D/fb_$n.log | head -3; done
