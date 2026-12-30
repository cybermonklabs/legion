# Codex `/new` outside a pod with a role: a person's message, a kill, and Escape

Three new selections of the host `codex`, case `handled`, placement `local`.
Each needs the store `file`, no `--base`, no proof patch and no new environment variable.
`HOST_RECORDS_CODEX_LAYOUT_FILE` must be unset.
The driver is `275e8fe216d299a869b2b0a08ff225d03e398021`, on `dfdfda0d`. Its first launch is on the plain product.
All statements about the product are from reading commit `a4de762f7048e7dbe75f596426b2956a81f5b22b`.

The rule under test is the limit "Between `/new` and the first prompt on Codex" in [spec v50](dispatch://INFRA-8612/spec@v50):
a message that Codex does not have yet goes to the new thread, outside a pod only where the session holds a role.
A message in the older thread's own Codex queue stays there and shows once when a person resumes that thread.

## What counts across the two threads

[The architect's plan](dispatch://INFRA-8612/comment/e7c4ea20-c1a8-431f-8f37-69a56ae32798) decides it by what Codex already had at `/new`:

- **Codex had the message for the older thread:** it stays there. The new session answers its own copy and shows nothing. One copy over both threads is right, two are a fault (case 5 of the review).
- **Codex did not have it:** it goes to the new thread. It may show again in the older one once a person resumes that. The step `shown-in-both-threads` names such messages, and no row fails for them.

In each thread by itself, one message shows once at most. At the end each row counts the three setup messages (`handled-before`) again, over both threads: each must still stand once.

## Files

| File | What it is |
| --- | --- |
| `host-records-codex-moved-mail.ts` | New. The three rows and what they share |
| `host-records-codex-schedules.ts` | The driver's file at `dfdfda0d` with three more lines |
| `host-records-codex-scenarios.ts` | The driver's file at `dfdfda0d` with one more import and three more cases |

Copy all three into the driver's `scripts/e2e/lib`. No other file changes, and no existing row changes.

```
bash scripts/e2e/host-records-relay.sh --host codex --case handled --schedule new-thread-role-person --evidence-dir <new directory>
bash scripts/e2e/host-records-relay.sh --host codex --case handled --schedule new-thread-role-moved-kill --evidence-dir <new directory>
bash scripts/e2e/host-records-relay.sh --host codex --case handled --schedule new-thread-role-waiting --evidence-dir <new directory>
```

## What every row does

1. It starts a Codex of its own, outside a pod. The agent follows a topic and claims a role with its own tools.
2. It sends one ordinary session message, topic message and person's message. Each must show once in its own shape. This is a check of the setup, so a miss refuses the run.
3. It writes each look to `moved-mail.jsonl` in the host's directory before it judges the look. The file holds the plugin's inbox files, attempts, queue runs, rows in Codex's queue, relay frames with their answers, and lines.
4. It counts a message's own unique words over all rollouts of both threads. Two copies within one line count as two. A person's card counts as one.
5. It waits for the listener's copies and their answers, and then for 20 seconds (two of Codex's looks into its queue) and an idle thread. A late second copy therefore fails the row.

A failed setup step throws `Refusal`. A product failure has a sentence of its own.
A bare `Timed out waiting for ...` after the setup is also a failure. It can come from a resume, the role's holder or the fresh role mail.

## `new-thread-role-person`

The driver stops the plugin's first `codex queue` run with SIGSTOP and types `/new`.
It then sends a session message, a topic message and a person's message from Dispatch, and types the first prompt.
The run is refused unless both looks, before that prompt and once the new session is served, show the same stopped run and no trace of the later messages with Codex.
The plugin ends the stopped run itself after 30 seconds.
After the messages have shown, the driver kills Codex, resumes the new thread and brings every message again at a new stream sequence.
Then a person goes back to the older thread: the driver kills Codex, resumes that thread, and counts each thread by itself.

| Sentence, in the order in which the row asserts it | Meaning |
| --- | --- |
| `The role did not move to the new session after /new` | The listener names another holder |
| `A message that Codex did not have at /new did not reach the new session that holds the role: ...` | Lost for the new thread |
| `The older thread also showed a message after /new: ...` | It went to both threads, or to the wrong one |
| `Not after the new thread's first prompt: ...` | The line stands before the prompt |
| `The new session got the topic of the session before it` | The topic message came by a follow, so the row does not show the plugin's own move |
| `The new session showed a message more than once: ...` | A second copy |
| `The new session did not settle its copy of: ...` | The listener's copy has no `done`, or the message still stands in Codex's queue |
| `The resumed session did not settle a later copy of the ... message: ...` | The copy at a new sequence got no `done` |
| `A message that the new session had handled showed again after a restart: ...` | The record did not hide a repeat |
| `The new session did not keep the fresh role mail as one line` | The new session's own mail repeated or was lost |
| `Dispatch does not hold the person's message as delivered: ...` | Not exactly one attempt, or it is not `sent` or `queued`, has an error, or was never accepted |
| `One thread showed a message more than once after a person resumed the older thread: ...` | A second copy in one conversation |
| `The resumed older session did not settle its copy of: ...` | No `done`, or still in Codex's queue |
| `A message that the older session had handled before /new showed again: ...` | A setup message does not stand once. With `0 times` it is gone, not shown again |

The step `shape-of-the-persons-message` records whether the person's message came as typed words or as a card. No approved text promises typed words after a move to another session, so the row does not judge it.

## `new-thread-role-moved-kill`

The start is that of the row above.
While the first run still stands, the driver arranges to stop the next queue run too. That is the first one for the new thread.
The run is refused unless all of this holds at that second stop:

- the run belongs to the same plugin and names the new thread, and it carries one of the messages;
- the new session's record file holds the `queued-input` record of that message, which is the first durable trace of it there;
- no message has a row in Codex's queue or a line in any rollout.

Codex is then killed. The driver resumes the new thread, waits, counts, kills Codex again and resumes the older thread.

### Where each kind can come back

| Kind | Expected place | Why |
| --- | --- | --- |
| Session message (`session` and `stopped-run`) | The new thread, once | The listener copies the older session's unread direct mail to the session that took the role (`packages/envoy/cmd/listener/role_takeover.go:724`, `role_handover.go:470-495`). That copy has no `done` at the kill, so it comes again. For the message in the stopped run, the plugin finds the cut-off run "nowhere" twice and queues the message again (`packages/claude-envoy/src/codex/codex-takes.ts:172-173, 211-215`) |
| Person's message | The new thread, once, in any shape | The same copy: its frame is direct mail too. The spec's limit "A person's words on Codex after a kill" allows a card |
| Topic message | The older thread, once, after a person resumes it | The listener never copies topic mail (`role_takeover.go:714-728`). The new session does not follow the topic (`packages/claude-envoy/src/envoy-channel-server.ts:4056`). The new session's record holds only a digest, no words (`packages/envoy-client/src/host/records.ts:221-230`). Only the older session's consumer still has the message, since its frame got no `done` (`envoy-channel-server.ts:3010, 3084-3087`) |

The row wants the session's and the person's mail in the new thread, and the topic message in at least one of the two. Until somebody resumes the older thread, nobody sees the topic message.

| Sentence, in order | Meaning |
| --- | --- |
| `A message that Codex did not have at the kill did not show in the resumed new thread: ...` | A session's or person's message is lost there |
| `The resumed new thread showed a message more than once after the kill: ...` | A second copy |
| `The resumed new session did not settle its copy of: ...` | No `done`, or still in Codex's queue |
| `The topic message was lost at the kill: neither thread shows it, also after a person resumed the older one` | Lost for good |
| `One thread showed a message more than once after a person resumed the older thread: ...` | A second copy in one conversation |
| `The resumed older session did not settle its copy of: ...` | No `done`, or still in Codex's queue |
| `A message that the older session had handled before /new showed again: ...` | A setup message does not stand once. With `0 times` it is gone, not shown again |

The step `the-topic-message-came-back` records in which thread the topic message showed. The row does not judge that.

## `new-thread-role-waiting`

The model starts a tool call of 60 seconds. A session message and a topic message arrive and wait in the plugin's `waiting/`.
The driver presses Escape, types `/new` and gives the first prompt.
The run is refused unless, right before Escape, both files are in the older thread's `waiting/`, nothing else has the messages, the tool has no answer and the call is less than 7 seconds old.
(`exec_command` gives a long command back after 10 seconds, and the plugin's hook then takes the inbox.)

Nothing stops a queue run here, so the row records what happens to each message and judges by that:

- **Codex had it for the older thread:** a look after Escape found it in that thread's Codex queue, or found its line there. Codex runs nothing by itself in an interrupted thread. So the row resumes the older thread and then wants one copy over both threads.
- **Codex did not have it:** it must show in the new thread.

`places-before-the-older-thread-is-resumed` and `places-at-the-end` in `moved-mail.jsonl` give the case for each message.

| Sentence, in order | Meaning |
| --- | --- |
| `The role did not move to the new session after /new` | As above |
| `A message that waited in the plugin at Escape reached neither the new session nor Codex: ...` | Lost |
| `One thread showed a message that waited at Escape more than once after /new: ...` | A second copy in one conversation, before anyone resumed the older thread |
| `The new session did not settle its copy of: ...` | No `done`, or still in Codex's queue |
| `A message that waited at Escape was lost: neither thread shows it, also after a person resumed the older one: ...` | Lost for good |
| `A message that Codex had for the older thread at /new showed more than once over both threads: ...` | **Case 5.** It counts only if `with-codex-in-the-older-thread` names the message |
| `One thread showed a message more than once after a person resumed the older thread: ...` | A second copy in one conversation |
| `The resumed older session did not settle its copy of: ...` | No `done`, or still in Codex's queue |
| `A message that the older session had handled before /new showed again: ...` | A setup message does not stand once. With `0 times` it is gone, not shown again |

## Controls: one changed rule for each row

Each control counts only if the row got past its refusals and failed with the sentence given here.

| Row | Change | Sentence that must appear |
| --- | --- | --- |
| `new-thread-role-person` | `packages/claude-envoy/src/codex/codex-take-rule.ts:44-45`: a held role outside a pod counts as none. Line 44 becomes `if (isPod) return "next"`, and line 45 becomes `return role === "not known" ? "wait" : "leave"` | `A message that Codex did not have at /new did not reach the new session that holds the role: topic` |
| `new-thread-role-moved-kill` | `packages/claude-envoy/src/codex/codex-takes.ts:212`: `return "lost"` becomes `return "shown"`, so a message whose queue run was cut off counts as shown | `A message that Codex did not have at the kill did not show in the resumed new thread: ` and the name that the step `the-cut` gives as `carried` |
| `new-thread-role-waiting` | `packages/claude-envoy/src/codex/codex-delivery.ts:193`: take out `await options.queue(item, undefined, handoff)`, and line 169 (`const handoff = ...`) with it, since `noUnusedLocals` is on. So what waits at a turn's end is taken from `waiting/` and given to nobody | `A message that waited in the plugin at Escape reached neither the new session nor Codex: ` with `topic` in the list |

The change of the first control does not turn `new-thread-role-waiting` red if Codex had both messages before the first prompt, because the plugin then has nothing left to move.
In the third control the session message can still show, by the listener's copy. The topic message cannot.

The unchanged row must pass before its control counts. The third row is expected red at `a4de762f`, so its control counts only at the repaired head.
The plan replaces the code that all three controls change. Find each rule again in `src/codex/codex-whereabouts.ts` and `codex-takes.ts` at that head.

## What reading says the unchanged product does

1. **`new-thread-role-person`:** the person's message comes as a card. Dispatch lets only the older session take the attempt, and the listener's copy comes before the plugin's own moved message.
2. **`new-thread-role-moved-kill`:** the session's and the person's mail shows in the new thread, and again in the older one after its resume. The listener copies direct mail and does not mark it read.
3. **`new-thread-role-waiting`:** the session message shows in the new thread by the listener's copy, and in the older one by that thread's own Codex queue. That is case 5, so this row is expected red at `a4de762f`.

The first two are no red. The steps named above record them.

## What the rows do not show

- **The topic message's own trace in the second row.** By reading, the first queue run for the new thread carries the listener's copy of `stopped-run`. The topic message is then only in the plugin's memory. `the-cut` names what the run carried.
- **The time in which the role is "not known".** While the role moves, a message that comes out of the plugin's line behind a queue run is not moved (`codex-takes.ts:375-381`). The stopped run lasts until the role has moved, so the rows step over this.
- **The first row's restart with an unread copy.** Every copy is answered before that kill.
- **Which way the session's and the person's messages came.** The listener's copy and the plugin's move give the same line. Only the topic message proves the plugin's move.
- **Mail that arrives at the moment of Escape.** The files are seen in `waiting/` just before the key press, not at it.
- Pods, the shared app server, `/resume` and native Envoy.
