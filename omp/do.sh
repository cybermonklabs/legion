cp -r $S/omp/files/new/. .; bunx oxfmt packages/coding-agent/test/agent-session-aside-delivery.test.ts > /dev/null 2>&1; run red test/agent-session-aside-delivery.test.ts "an aside that missed its run"
cp -r $S/omp/files/fix/. .; run green test/agent-session-aside-delivery.test.ts
grep -aE 'missed its run|^\(fail\)' /work/tmp/green.log | head -40 | sed 's/^/CTL g /'; grep -aB2 -A14 '^error:' /work/tmp/green.log | head -60 | sed 's/^/CTL e /'
grep -aB2 -A30 '^error:' /work/tmp/red.log | grep -a -A26 'MISSED\|NEXT' | head -60 | sed 's/^/CTL r /'
D=packages/coding-agent/src/session; AS=$D/agent-session.ts; IB=$D/irc-bridge.ts
con() { # <label> <file> <from> <to>
  cp -r $S/omp/files/fix/. .; bun $S/omp/files/ctl.ts $2 "$3" "$4" || { say "$1 NOT MADE"; return; }; run $1 test/agent-session-aside-delivery.test.ts "missed its run|idle window holds"; }
con c-idle $AS 'if (this.isStreaming || waitsBehindOthers) {' 'if (this.isStreaming || (waitsBehindOthers && false)) {'
con c-await $AS '(this.#irc.hasWakeable() || this.#ircWakesAwaitingCompaction > 0);' 'this.#irc.hasWakeable();'
cp -r $S/omp/files/fix/. .; bun $S/omp/files/ctl.ts $AS '!this.#fullContextHold.active &&\n\t\t\t\t' ''; run c-hold test/agent-session-full-context-hold.test.ts
con c-drain $AS '...this.#irc.drainIdleWakes(),\n\t\t\t\t...this.#irc.drainPending(),' '...this.#irc.drainPending(),\n\t\t\t\t...this.#irc.drainIdleWakes(),'
con c-back $IB 'if (this.#idleWakes.length > 0) this.#idleWakes.unshift(...records);\n\t\telse this.#asides.unshift(...records);' 'this.#asides.push(...records);'
con c-back-asides $IB 'if (this.#idleWakes.length > 0) this.#idleWakes.unshift(...records);\n\t\telse this.#asides.unshift(...records);' 'this.#asides.unshift(...records);'
con c-poll $AS 'this.#queueIdleWakesForRun();\n\t\t\tconst records' 'const records'
con c-flush $IB '...this.drainIdleWakes(), ...this.drainPending()' '...this.drainPending(), ...this.drainIdleWakes()'
con c-resume $AS 'this.#irc.queueAside([normalizedAppMessage]);\n\t\t\t\tthis.#resumeStrandedIrcAsides();\n\t\t\t\treturn false;' 'this.#irc.queueAside([normalizedAppMessage]);\n\t\t\t\treturn false;'
con c-pool $AS 'this.#workPoolYieldItems.length === 0 &&\n\t\t\t\t(this.#irc.hasWakeable()' '(this.#irc.hasWakeable()'
con c-blocked $AS 'if (!this.#queuedMessageDrainBlocked && this.#canAutoContinueForFollowUp() && this.agent.hasQueuedMessages()) {' 'if (this.#canAutoContinueForFollowUp() && this.agent.hasQueuedMessages()) {'
cp -r $S/omp/files/fix/. .; cp -r $S/omp/files/new/. .
AS=packages/coding-agent/src/session/agent-session.ts; IB=packages/coding-agent/src/session/irc-bridge.ts
F="packages/coding-agent/test/agent-session-aside-delivery.test.ts packages/coding-agent/test/agent-session-full-context-hold.test.ts $AS $IB packages/coding-agent/CHANGELOG.md"
mkdir -p /work/tmp/pre; cp $F /work/tmp/pre/; bunx oxfmt $(echo $F | cut -d" " -f1-4) > /work/tmp/fmt.log 2>&1; say "oxfmt exit $?"; for f in $F; do diff -u --label a/$f --label b/$f /work/tmp/pre/$(basename $f) $f; done | base64 -w 200 | sed 's/^/FMT /'
timeout 1500 bun run check:ts > /work/tmp/check.log 2>&1; say "check:ts exit $?"; grep -aE 'error|✖|×' /work/tmp/check.log | grep -v 'No type errors\|0 errors' | head -20 | sed 's/^/CTL c /'
for f in agent-session-full-context-hold agent-session-queued-flood agent-session-queued-policy agent-session-mid-turn-compaction-dead-end agent-session-aside-trigger-turn agent-session-auto-compaction-queue acp-agent-turns acp-rewind agent-session-before-agent-start-prompt-override agent-session-dispose-refuses-new-work agent-session-manual-retry; do run $f test/$f.test.ts; done
con c-idle $AS 'if (this.isStreaming || waitsBehindOthers) {' 'if (this.isStreaming || (waitsBehindOthers && false)) {'
con c-drain $AS '...this.#irc.drainIdleWakes(),\n\t\t\t\t...this.#irc.drainPending(),' '...this.#irc.drainPending(),\n\t\t\t\t...this.#irc.drainIdleWakes(),'
con c-poll $AS 'this.#queueIdleWakesForRun();\n\t\t\tconst records' 'const records'
