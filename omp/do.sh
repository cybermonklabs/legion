cp -r $S/omp/files/new/. .; run red test/agent-session-aside-delivery.test.ts "an aside that missed its run"
grep -aE '^\(pass\)|^\(fail\)|^[ +-].*(EARLY|LATE|RUN)' /work/tmp/red.log | head -60 | sed 's/^/CTL r /'
cp -r $S/omp/files/fix/. .; run green test/agent-session-aside-delivery.test.ts
grep -aE 'missed its run|^\(fail\)' /work/tmp/green.log | head -40 | sed 's/^/CTL g /'; grep -aB2 -A14 '^error:' /work/tmp/green.log | head -60 | sed 's/^/CTL e /'
for f in agent-session-aside-trigger-turn agent-session-auto-compaction-queue acp-agent-turns acp-rewind agent-session-before-agent-start-prompt-override agent-session-dispose-refuses-new-work agent-session-manual-retry; do run $f test/$f.test.ts; done
F="packages/coding-agent/test/agent-session-aside-delivery.test.ts packages/coding-agent/src/session/agent-session.ts packages/coding-agent/src/session/irc-bridge.ts"
mkdir -p /work/tmp/pre; cp $F /work/tmp/pre/; bunx oxfmt $F > /work/tmp/fmt.log 2>&1; say "oxfmt exit $?"; for f in $F; do diff -u --label a/$f --label b/$f /work/tmp/pre/$(basename $f) $f; done | base64 -w 200 | sed 's/^/FMT /'
timeout 1500 bun run check:ts > /work/tmp/check.log 2>&1; say "check:ts exit $?"; grep -aE 'error|✖|×|warning' /work/tmp/check.log | head -20 | sed 's/^/CTL c /'
