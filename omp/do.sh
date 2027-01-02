run base test/agent-session-aside-delivery.test.ts
run base2 test/agent-session-aside-trigger-turn.test.ts
run base3 test/agent-session-auto-compaction-queue.test.ts
tail -15 /work/tmp/base.log | sed 's/^/CTL t /'
