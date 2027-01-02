#!/usr/bin/env bash
cd /legion/scratch/tmp/fd-tester7; export CHANGE_BASE=eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882; N=511b12b0c5e16fc6993e35654a41b481b5a7645b
bash j/push.sh $N n1 || exit 1
( bash j/push.sh $N nc no-ends ) &
bash j/launch.sh jn1:$(cat w/n1):legion-envoy-v106.0.1:keyfill,runningfill,restore &
exec 8<>w/tick2
until [ "$(wc -c < w/nc 2>/dev/null || echo 0)" -ge 40 ] && grep -q 'placed the Job' jn1.out 2>/dev/null; do read -r -t 15 -u 8; kill -0 $! 2>/dev/null || break; done
bash j/launch.sh jnc:$(cat w/nc):legion-envoy-v106.0.1:restore jn2:$(cat w/n1):legion-envoy-v102.3.0:runningfill
wait
