#!/usr/bin/env bash
cd /legion/scratch/tmp
tail --pid=56525 -f /dev/null
exec bash wr/th/run3.sh held2 refs/keep/main-0830
