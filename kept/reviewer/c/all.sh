#!/bin/bash
R=$TMPDIR/revC5
for i in $(seq 1 120); do grep -q READY $R/setup.log && break; sleep 2; done
while read f l; do $R/t.sh "$f" "$l"; echo "$l exit $(cat $R/$l.exit) $(grep -E '^ *[0-9]+ (pass|fail)' $R/$l.log | tr '\n' ' ')" >> $R/all.log; done <<'L'
src/zz-deepc3.test.ts deepc3
src/saved-line.test.ts own-saved
src/unwritten-frames.test.ts own-unwritten
extensions/ended-subagent-mail.test.ts own-esm
src/host-records-repeats.test.ts own-repeats
extensions/zz-child-repeat.test.ts child
src/zz-lead-fork.test.ts fork
src/zz_c2.test.ts c2
src/subagent-inbox.test.ts own-inbox
src/record-takeover.test.ts own-takeover
src/host-records-shell.test.ts own-shell
L
echo DONE >> $R/all.log
