# Claude Code: Send, Retry in the other mode, then Stop

Fixture: `host-records-claude-retry-stop.ts`, SHA-256 `6dae41a634f177c2481f338033a65d67b5dedb420df2c1b5b8d50198fda626c0`.
Registration: `python3 -I claude-retry-stop-wire.py <driver>/scripts/e2e/lib`, after the fixture is copied there.
It adds `stop/retried-then-stopped` (terminal) and `stop/retried-then-stopped-by-bridge`, both local.

It fails the product in two cases: the person is told "not run" of words that the agent has, or an attempt is lost.
A sentence about "this attempt" speaks of that attempt alone. The Stop's answer, Dispatch's mark and a sentence about "this message" speak of both attempts.
So it passes the mix that part E is to give: attempt 1 says "A stop withdrew this attempt before it ran." and attempt 2 says that its outcome is not known (dispatch://INFRA-8612/comment/7dc35398-49ec-4812-83f4-ca1d0f360ff9).
A pass does not show that part E writes these sentences: read `account` in `retried-then-stopped.jsonl` for what Dispatch told.
It refuses where it cannot tell.
The architect decided that a failure is shown to them before any product change (dispatch://INFRA-8612/comment/dd477ce3-ab6d-43c2-9c51-2d3f2a94d35a).

## State

- Three fresh readers each read an earlier version. The faults that they proved are repaired.
- The person's own words count as those of the one attempt that Dispatch accepted, since every other attempt comes as a card.
- One finding of the second reader is not taken over: a note that Claude Code still keeps back after the fresh prompt's request is one that it never sent, since the transcript only grows. It is no sign that the agent got it.
- A limit: a frame on the relay does not show that the plugin handed attempt 2 over.
- The last repairs (which words are sure, what still counts as held, and errors as refusals) have not been read by anyone else.
- This version has not been type-checked or run.
- Run it only on a head of part E that keeps Claude Code's host records. Run 2.1.311 and 2.1.358, since they treat queued notes differently.

## Controls, both to be confirmed by a run

1. Terminal, 2.1.311: in `packages/claude-envoy/src/claude-record-delivery.ts`, `savedWithdrawals` returns its input unfiltered. Attempt 2's card then stands while Dispatch marks attempt 2 as taken back.
2. Bridge: in `packages/daemon/internal/claudebridge/stop.go`, `settleStop` names attempt 1 as withdrawn and leaves it in `b.queue`. It then runs after the Stop. No pass on the bridge counts before this control has failed.
   `savedWithdrawals` waits 1.5 s and drops an id whose save is pending. Dispatch is then never told and the control stays green, so read the Stop's answer first.

## Matrix

```text
retry-stop-terminal-311|claude||2.1.311||stop/retried-then-stopped|
retry-stop-bridge-311|claude||2.1.311||stop/retried-then-stopped-by-bridge|
retry-stop-terminal-358|claude||2.1.358||stop/retried-then-stopped|
retry-stop-bridge-358|claude||2.1.358||stop/retried-then-stopped-by-bridge|
```
