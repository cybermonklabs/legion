#!/bin/bash
# st.sh <log prefix> <k>...: one line for each run, and its red targets, into /dev/shm/st.<prefix>.
cd /legion/scratch/tmp/i10462/f/board/n
p=$1
shift
{
  date -u +%T
  for k in "$@"; do
    tail -c 9000 $p.$k.log 2>/dev/null | tr '\r' '\n' | sed 's/\x1b\[[0-9;]*[A-Za-z]//g' > /dev/shm/st.one
    echo "$k: $(grep -a '^Executed' /dev/shm/st.one) $(grep -aoE '2027[0-9T]+Z-[0-9a-f]{12}-[0-9a-f]{4}' /dev/shm/st.one | tail -1) $(grep -aE '^\[[0-9,]+ / ' /dev/shm/st.one | tail -1 | cut -c1-120)"
    grep -aE '^//.*(FAILED|TIMEOUT|NO STATUS)' /dev/shm/st.one | sort -u | cut -c1-200
  done
  echo END
} > /dev/shm/st.$p 2>&1
cat /dev/shm/st.$p
