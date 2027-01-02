# usage: loopwait.sh <scratch commit> ; waits for the loop's END line of this commit and prints its part of the log
timeout 3400 bash -c "tail -n +1 -F $TMPDIR/impl9/loop2.log 2>/dev/null | grep -m1 -E 'END $1|LOOP OVER\$|LEGION_REMOTE_TEST_EXIT'" | cut -c1-120
sed 's/^[0-9TZ:.-]* //' $TMPDIR/impl9/loop2.log | grep -v 'go: downloading\|^P@TCH' | sed -n "/^BEGIN $1/,\$p" | cut -c1-400
