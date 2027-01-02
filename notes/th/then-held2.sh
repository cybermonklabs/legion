#!/usr/bin/env bash
cd /legion/scratch/tmp
while pgrep -f 'bash wr/dh/then-main.sh' > /dev/null || [ "$(pgrep -fc 'bash wr/dh/run.sh ')" -gt 1 ]; do sleep 10; done
exec bash wr/th/run3.sh held2 refs/keep/main-0830
