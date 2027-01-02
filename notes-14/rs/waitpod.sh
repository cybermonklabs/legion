#!/bin/bash
# waits until the running remote-test client names its Job, then writes the pod name
for i in $(seq 1 56); do
  j=$(ps -eo args | grep -o 'legion-rt-[a-z0-9]\{5\}\(-[a-z0-9]\{5\}\)\?' | sort -u | tail -1)
  if [ -n "$j" ]; then
    case $j in
      legion-rt-?????-?????) p=$j;;
      *) p=$(kubectl --context theorem-us-central1 -n builds get pods -l batch.kubernetes.io/job-name=$j -o name --request-timeout=20s 2>/dev/null | tail -1); p=${p#pod/};;
    esac
    if [ -n "$p" ]; then echo $p | tee $TMPDIR/rs/looppod; exit 0; fi
  fi
  grep -o 'LEGION_REMOTE_TEST_EXIT=[0-9]*' $TMPDIR/rs/loop3.log | tail -1 | grep -q . && [ $TMPDIR/rs/loop3.log -nt $TMPDIR/rs/waitpod.sh ] && { echo ended; tail -c 600 $TMPDIR/rs/loop3.log; exit 1; }
  sleep 5
done; echo "no Job yet"; ps -eo etimes,args | grep -i remote-test | grep -v grep | cut -c1-160
