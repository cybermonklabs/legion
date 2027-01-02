#!/bin/bash
# runhead.sh <sha> <branch> <labels> <log>
cd $TMPDIR/i10462
for i in $(seq 1 60); do [ "$(git ls-remote https://github.com/cybermonklabs/legion refs/heads/$2 | cut -c1-40)" = "$1" ] && break; sleep 15; done; sleep 15
rm -f $4
bash tools/bz.sh $1 $PWD/$3 $PWD/$4 >/dev/null 2>&1
echo "RUN $2 $1"
python3 tools/reds.py $4 | cut -c1-220 | grep -v level= | head -40
tr '\r' '\n' < $4 | grep -aE '^Executed|; cap |TIMEOUT|FAILED TO BUILD|^ERROR: /work|undefined|declared and not used|unreachable func|usage:|run record receipt' | cut -c1-200 | sort -u | head -30
