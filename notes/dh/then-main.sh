#!/usr/bin/env bash
cd /legion/scratch/tmp
while pgrep -f 'bash wr/dh/run.sh pr ' > /dev/null && pgrep -f 'bash wr/dh/run.sh fix ' > /dev/null; do sleep 5; done
exec bash wr/dh/run.sh main refs/keep/main-0830
