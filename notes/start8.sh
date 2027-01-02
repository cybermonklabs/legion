D=/legion/scratch/tmp/fd; for _ in $(seq 1 500); do grep -aq 'runs the test\|job ended' $D/w6r.out 2>/dev/null && break; [ -s $D/w6r.sum ] && break; sleep 5; done; bash $D/queue8.sh
