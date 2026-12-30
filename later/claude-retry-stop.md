# Claude Code: Send, Retry in the other mode, then Stop

Fixture: `host-records-claude-retry-stop.ts`, SHA-256 `019eb3b931244f1bb779e4523de10418b6d5b15e1d712cc73acde8d1251299cd`.
Registration: `python3 -I claude-retry-stop-wire.py <driver>/scripts/e2e/lib`, after the fixture is copied there.
It adds `stop/retried-then-stopped` (terminal) and `stop/retried-then-stopped-by-bridge`, both local.

It fails the product in two cases: the person is told that the message did not run and the agent has its words in either attempt, or an attempt is lost.
It refuses where it cannot tell.
The architect decided that a failure is shown to them before any product change (dispatch://INFRA-8612/comment/dd477ce3-ab6d-43c2-9c51-2d3f2a94d35a).

## State

- A fresh reader read the version before this one and named nine faults of the judge. Eight are repaired; the ninth is a limit: a frame on the relay does not show that the plugin handed attempt 2 over.
- The repaired version has not been read again, type-checked or run.
- Run it only on a head of part E that keeps Claude Code's host records. Run 2.1.311 and 2.1.358, since they treat queued notes differently.

## Controls, both to be confirmed by a run

1. Terminal, 2.1.311: in `packages/claude-envoy/src/claude-record-delivery.ts`, `savedWithdrawals` returns its input unfiltered. Attempt 2's card then stands while Dispatch marks attempt 2 as taken back.
2. Bridge: in `packages/daemon/internal/claudebridge/stop.go`, `settleStop` names attempt 1 as withdrawn and leaves it in `b.queue`. It then runs after the Stop. No pass on the bridge counts before this control has failed.

## Matrix

```text
retry-stop-terminal-311|claude||2.1.311||stop/retried-then-stopped|
retry-stop-bridge-311|claude||2.1.311||stop/retried-then-stopped-by-bridge|
retry-stop-terminal-358|claude||2.1.358||stop/retried-then-stopped|
retry-stop-bridge-358|claude||2.1.358||stop/retried-then-stopped-by-bridge|
```
