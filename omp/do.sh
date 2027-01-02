cp -r $S/omp/files/second/. .
F="packages/coding-agent/test/agent-session-aside-delivery.test.ts packages/coding-agent/test/agent-session-full-context-hold.test.ts packages/coding-agent/src/session/agent-session.ts packages/coding-agent/src/session/irc-bridge.ts"
mkdir -p /work/tmp/pre; cp $F /work/tmp/pre/; bunx oxfmt $F > /work/tmp/fmt.log 2>&1; say "oxfmt exit $?"; for f in $F; do diff -u --label a/$f --label b/$f /work/tmp/pre/$(basename $f) $f; done | base64 -w 200 | sed 's/^/FMT /'
timeout 1500 bun run check:ts > /work/tmp/check.log 2>&1; say "check:ts exit $?"; grep -aE 'error|✖|×' /work/tmp/check.log | grep -v 'No type errors\|0 errors' | head -20 | sed 's/^/CTL c /'
for f in agent-session-aside-delivery agent-session-full-context-hold agent-session-queued-flood; do run $f test/$f.test.ts; done
