#!/usr/bin/env bash
# launches the runs on the join 511b12b0c5, one at a time, without the lock (the architect, eecdca06, 12:38Z); only what has no Job yet
cd /legion/scratch/tmp/fd-tester7; n=$(<w/n1) c=$(<w/nc); v=legion-envoy-v
exec bash j/launch.nolock.sh jnc:$c:${v}106.0.1:restore jn2:$n:${v}102.3.0:runningfill jn3:$n:${v}106.0.1:conversation,locks,killed,fresh,events,read_token,threewaits
