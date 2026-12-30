# Claude Code: Send, Retry in the other mode, then Stop

Fixture: `host-records-claude-retry-stop.ts`, SHA-256 `3a04e56efa1e9fece44274eab01a8778981069396fc84f47689e1852a7fd4b7a`.
Registration: `python3 -I claude-retry-stop-wire.py <driver>/scripts/e2e/lib`, after the fixture is copied there.
It adds `stop/retried-then-stopped` (terminal), `stop/retried-then-stopped-by-bridge` and `stop/stopped-on-its-line` (terminal, below 2.1.333 only), all local.

It fails the product in eight cases:

- The person is told "not run" of words that the agent has. A line that stands counts, also where a notice tells the agent not to act on it.
- A line stood at the Stop, no request had carried it, and the person is not told that its outcome is not known.
- An attempt is lost, or it ended and only the host's record says how.
- An earlier attempt comes back beside the Retry after the Stop.
- The Retry after the Stop does not show, or shows more than once. It has a key of its own, so it always has to show.
- The stopped message comes back by itself after a restart.
- One request holds the words more often than there were attempts, or one attempt twice.
- On a 2.1.311 terminal, the notice names a card too.

The architect decided the second in dispatch://INFRA-8612/comment/1f4f2f01-e454-415e-becf-3ab80f765b19, and took the rule for the Retry out of part E in dispatch://INFRA-8612/comment/8c54ba02-3165-43b9-a153-307d7abd7057.
The notice names typed lines only. A card gets none, also as the second attempt, so a notice that names one of two lines is right.
A sentence about "this attempt" speaks of that attempt alone. The Stop's answer, Dispatch's mark and a sentence about "this message" speak of both attempts.
So it passes the mix that part E is to give where attempt 1 has no line: attempt 1 says "A stop withdrew this attempt before it ran." and attempt 2 says that its outcome is not known (dispatch://INFRA-8612/comment/7dc35398-49ec-4812-83f4-ca1d0f360ff9). On a 2.1.311 terminal both have their line, so both have to say "not known".
A pass does not show that part E writes these sentences: read `account` in `retried-then-stopped.jsonl` for what Dispatch told.
It refuses where it cannot tell, also where a line stood at the Stop on 2.1.311 and no notice names it.
The architect decided that a failure is shown to them before any product change (dispatch://INFRA-8612/comment/dd477ce3-ab6d-43c2-9c51-2d3f2a94d35a).

## State

- Seven fresh readers each read an earlier version. The faults that they proved are repaired.
- The person's own words count as those of the one attempt that Dispatch accepted, since every other attempt comes as a card.
- One finding of the second reader is not taken over: a note that Claude Code still keeps back after the fresh prompt's request is one that it never sent, since the transcript only grows. It is no sign that the agent got it.
- A limit: a frame on the relay does not show that the plugin handed attempt 2 over.
- Not driven here, and left to part E's own tests: attempt 1 has its line and attempt 2 has none yet, Claude Code refuses the note, and the process dies between the note and the saved record.
- Nothing counts as lost unless the turn of the fresh prompt has ended.
- The stream drops a Retry in a mode that was used before. So the last Retry of one message uses the other mode and comes through Envoy. Where both modes were used, the driver hands the frame over itself, with a key and a time of its own.
- A restart is driven for one line, and for one of the two orders with a Retry before the Stop. The other order has none.
- On 2.1.333 and later it does not judge the notice: a notice that names a standing card passes there, and so does a Retry that shows once.
- After a restart it waits 75 s, since Envoy sends an unanswered message again after 60 s.
- The seventh reader found one fault that could blame the product for a failed step of the driver. It is repaired: a count of what came back later is a verdict only if the fresh turn ended and the driver saw it. Words that show twice need a Stop that took effect, and no whole fresh turn, since too many copies are proof by themselves.
- After that reader, the check on too few names in the notice went out, and every Retry has to show, as the architect decided.
- The eighth reader read those changes. Its four findings are repaired: "not told" is a verdict only after a Stop that took effect and a whole fresh turn, a notice that names a card fails, words that show twice fail, and the wait after the last Retry is 75 s. The same reader then read the repairs and gave one more edit, which is made as given.
- Wrong words for an attempt that was taken back do not fail the row, since a late save may rightly read "not known". Read `account` by hand.
- If Claude Code refuses the notice, the Stop answers `cannot_stop`, and the row refuses.
- This version has not been type-checked or run.
- Run it only on a head of part E that keeps Claude Code's host records. Run 2.1.311 and 2.1.358, since they treat queued notes differently.

## Controls, to be confirmed by a run

`stopped-on-its-line` on part E before the architect's rule: it says "not run" of the line that stands.
For the Retry after the Stop, on `stop/stopped-on-its-line` alone: in `packages/envoy-client/src/host/identity.ts`, `namesOf` makes the `later-attempt` name from `person.id` also where there is a key. The host then hides a Retry with a key of its own.
It is no clean control for the row with a Retry before the Stop: at a 2.1.311 terminal attempt 2 then waits and has no line, and on the bridge and on 2.1.358 the row stays green.
Bridge, and any head without part E's Stop repairs: attempt 1 is red as "the person is told nothing", since Dispatch marks only the newest attempt.

For the row with a Retry before the Stop:

1. Terminal, 2.1.311: in `packages/claude-envoy/src/claude-record-delivery.ts`, `savedWithdrawals` returns its input unfiltered. Attempt 2's card then stands while Dispatch marks attempt 2 as taken back.
2. Bridge: in `packages/daemon/internal/claudebridge/stop.go`, `settleStop` names attempt 1 as withdrawn and leaves it in `b.queue`. It then runs after the Stop. No pass on the bridge counts before this control has failed.
   `savedWithdrawals` waits 1.5 s and drops an id whose save is pending. Dispatch is then never told and the control stays green, so read the Stop's answer first.

## Matrix

```text
retry-stop-terminal-311|claude||2.1.311||stop/retried-then-stopped|
retry-stop-bridge-311|claude||2.1.311||stop/retried-then-stopped-by-bridge|
stop-on-line-311|claude||2.1.311||stop/stopped-on-its-line|
retry-stop-terminal-358|claude||2.1.358||stop/retried-then-stopped|
retry-stop-bridge-358|claude||2.1.358||stop/retried-then-stopped-by-bridge|
```
