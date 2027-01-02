#!/usr/bin/env bash
cd /legion/scratch/tmp/fd-tester7; exec 8<>w/tick3
placed() { local l; [ -f "$1.out" ] || return 1; while IFS= read -r l; do [[ $l == *'placed the Job'* ]] && return 0; done < "$1.out"; return 1; }
until placed jn2; do read -r -t 15 -u 8; done
bash j/launch.sh jn3:$(<w/n1):legion-envoy-v106.0.1:conversation,locks,killed,fresh,events,read_token,threewaits
