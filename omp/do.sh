cp -r $S/omp/files/new/. .; run red test/agent-session-aside-delivery.test.ts "an aside that missed its run"
cp -r $S/omp/files/fix/. .; run green test/agent-session-aside-delivery.test.ts
grep -aE 'missed its run|^\(fail\)' /work/tmp/green.log | head -40 | sed 's/^/CTL g /'; grep -aB2 -A14 '^error:' /work/tmp/green.log | head -60 | sed 's/^/CTL e /'
D=packages/coding-agent/src/session; AS=$D/agent-session.ts; IB=$D/irc-bridge.ts
con() { # <label> <file> <from> <to>
  cp -r $S/omp/files/fix/. .; bun $S/omp/files/ctl.ts $2 "$3" "$4" || { say "$1 NOT MADE"; return; }; run $1 test/agent-session-aside-delivery.test.ts; }
con c-idle $AS 'if (this.isStreaming || this.#irc.hasWakeable() || this.#ircWakesAwaitingCompaction > 0) {' 'if (this.isStreaming) {'
con c-await $AS ' || this.#ircWakesAwaitingCompaction > 0) {' ') {'
con c-drain $AS '...this.#irc.drainIdleWakes(),\n\t\t\t\t...this.#irc.drainPending(),' '...this.#irc.drainPending(),\n\t\t\t\t...this.#irc.drainIdleWakes(),'
con c-back $IB 'if (this.#idleWakes.length > 0) this.#idleWakes.unshift(...records);\n\t\telse this.#asides.unshift(...records);' 'this.#asides.push(...records);'
con c-back-asides $IB 'if (this.#idleWakes.length > 0) this.#idleWakes.unshift(...records);\n\t\telse this.#asides.unshift(...records);' 'this.#asides.unshift(...records);'
con c-poll $AS 'this.#queueIdleWakesForRun();\n\t\t\tconst records' 'const records'
con c-flush $IB '...this.drainIdleWakes(), ...this.drainPending()' '...this.drainPending(), ...this.drainIdleWakes()'
con c-resume $AS 'this.#irc.queueAside([normalizedAppMessage]);\n\t\t\t\tthis.#resumeStrandedIrcAsides();\n\t\t\t\treturn false;\n\t\t\t}\n\t\t\toutcome.sessionClaimed' 'this.#irc.queueAside([normalizedAppMessage]);\n\t\t\t\treturn false;\n\t\t\t}\n\t\t\toutcome.sessionClaimed'
cp -r $S/omp/files/fix/. .
F="packages/coding-agent/test/agent-session-aside-delivery.test.ts $AS $IB packages/coding-agent/CHANGELOG.md"
mkdir -p /work/tmp/pre; cp $F /work/tmp/pre/; bunx oxfmt $(echo $F | cut -d' ' -f1-3) > /work/tmp/fmt.log 2>&1; say "oxfmt exit $?"; for f in $F; do diff -u --label a/$f --label b/$f /work/tmp/pre/$(basename $f) $f; done | base64 -w 200 | sed 's/^/FMT /'
