#!/bin/bash
# prog.sh <log>: waits for nothing, prints where a run stands
tr '\r' '\n' < $1 | sed 's/\x1b\[[0-9;]*[A-Za-z]//g' | grep -a '^\[' | tail -1 | cut -c1-170
tr '\r' '\n' < $1 | sed 's/\x1b\[[0-9;]*[A-Za-z]//g' | grep -aE "^(ERROR: /|nogo: nogo|FAIL: |TIMEOUT: )|^packages/\S+\.go:[0-9]+:[0-9]+: " | cut -c1-230 | sort -u | head -20
