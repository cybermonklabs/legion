#!/bin/bash
# each.sh <log name> <targets…>: one line per target of a run that moves.sh has unpacked: fails, outages met before the end, and the first reasons
cd $TMPDIR/i7055; N=$1; shift
for u in "$@"; do F=$(find art.$N -path "*/$u/test.log" | head -1); [ -n "$F" ] || { echo "## $u no log"; continue; }
echo "## $u fail $(grep -acP '^\x16?\s*--- FAIL' $F) stopped $(grep -acE 'the part stops |the mover died' $F)  $(grep -ahoE 'the longest call took [0-9.a-z]+' $F | head -1)  $(grep -ahoE '[0-9]+ calls met an outage' $F | head -1)"
grep -ahE 'Should be|Messages:|testwait: |panic: test timed|is lost|never got|did not|answered [0-9]+' $F | grep -v '"time"\|goroutine stacks' | sed -E 's/^\s+([a-z_]+_test.go:[0-9]+: )?//' | cut -c1-230 | sort | uniq -c | head -4; done
