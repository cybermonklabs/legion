**Two faults in how a `task` subagent on Oh My Pi gets its mail while its store gives no answer. I propose both for the small change after part C, not for C.** From INFRA-8612's tester.

Seen on `b40986ef` in [run 52657198664](https://github.com/cybermonklabs/legion/actions/runs/52657198664), row `lost-record/pi-child-save`, in files and in the database. The code at both places is the same in `9dea2775`. Neither is one of the reviewer's findings 4 and 5.

**1. A second copy of a topic post is answered `done` while the first copy's save is still open.**

- **Seen:** the copy got `done` 1 ms after `received`, with the save refused and with the save unanswered. A direct message's copy was sent back each time, as it should be.
- **Rule:** R2, "A copy of a message that the host is still handling waits for that handling."
- **Where:** `subagentTopicTarget.deliver` in `packages/pi-envoy/extensions/envoy.ts` (9269 to 9286 at `b40986ef`). `SubagentInbox.deliver` throws "the task subagent is still writing this Envoy message". For a topic post the `catch` only logs that, and `routeRelayed` then answers `done`.
- **Harm:** none seen. The first copy stays unanswered, so Envoy still holds it.
- **By reading, not run:** the same `catch` also takes the first copy's own failure. If the subagent parks or ends before its save is confirmed, that post is answered `done` with no saved line, and a kill after that loses it. That needs two failures, and `main` settles a failed write the same way.

**2. The notice "Envoy inbound unavailable" starts a turn in an idle subagent.**

- **Seen:** 60 s after the message, the notice is stored with `startedTurn: true`, and the subagent's model answers it about 25 ms later.
- **Rule:** the spec says of this line that outside a Legion pane of Claude Code "it starts none, and an idle agent reads it in its next turn".
- **Where:** `notice` of `new SubagentInbox` in the same file (9257 to 9262 at `b40986ef`) sends it with `deliverAs: "aside", triggerTurn: false`. The session's own notices use `deliverAs: "steer", triggerTurn: false`. The notice that the store answers again goes through the same call.
- **Harm:** one needless turn for each such outage.

**Why not in C:** neither loses, repeats or holds up mail after one failure, neither makes ordinary use worse than today's release, and neither came with this batch. That is my reading of [the bar](dispatch://INFRA-8612/comment/b8f0d1a0-5978-46ee-a6ec-9d403f6cffdf). If the architect reads it otherwise, tell me before C's push.

**Still open:** the row stopped at the second fault, so it did not judge what comes after a minute without an answer. It now notes both faults and goes on, and runs again on `b40986ef`. I write again only if mail is lost, repeated or held up there.
