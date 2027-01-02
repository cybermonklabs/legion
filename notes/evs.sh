#!/usr/bin/env bash
# usage: evs.sh <name>; the stored test output of the run <name>, as art/<name>/out.txt
D=/legion/scratch/tmp/fd; n=$1; u=$(grep -aoE 'gs://[^ ]*artifacts.tar.gz' $D/$n.log | head -1); [ -n "$u" ] || { echo "no archive in $n.log"; exit 1; }
mkdir -p $D/art/$n; bash $D/dl.sh "$u" $D/art/$n/a.tgz || exit 1
tar xzOf $D/art/$n/a.tgz --wildcards './ordinary/testlogs/*/test.log' > $D/art/$n/out.txt; tar xzOf $D/art/$n/a.tgz --wildcards './ordinary/go-test-events/*.jsonl' > $D/art/$n/ev.jsonl; wc -l $D/art/$n/out.txt
