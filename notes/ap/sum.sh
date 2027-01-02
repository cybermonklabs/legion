#!/usr/bin/env bash
# sum.sh <log name>: waits for the Job of wr/log/<name>.log, then counts what its cases did
D=/legion/scratch/tmp; F=$D/wr/log/$1.log; until grep -qa 'JOB EXIT' $F 2>/dev/null; do sleep 10; done
grep -a ' EXIT' $F; L=$(grep -aoE '/legion/scratch/tmp/legion-remote-test-[^ ]*\.log' $F | tail -1); echo "log: $L"; [ -n "$L" ] || { tail -4 $F | cut -c1-300; exit 0; }
grep -aoE 'THLOG [a-z-]+ [0-9]+ [A-Z]+ ?[0-9]*' "$L" | awk '{print $2,$4,$5}' | sort | uniq -c
grep -aE 'THLOG [a-z-]+ [0-9]+ (STUCK|ERROR)' "$L" | head -6 | cut -c1-1500; grep -aE 'THLOG (waited|calm|loaded) [01] ' "$L" | cut -c1-1300; grep -aE 'THLOG (heading|bare)-[a-z]+ 0 ' "$L" | cut -c1-700
grep -aE '^ +[0-9]+ (passed|failed|flaky)|Error:|✘|TH case repaired|a document in a hidden tab|PASSED in|FAILED in|TIMEOUT' "$L" | cut -c1-230 | sort | uniq -c | head -40
