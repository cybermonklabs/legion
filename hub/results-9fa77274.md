# Tester's #13157 runs at 9fa77274

Head `9fa77274b39054508b02f5432ed91d433884de53`, one commit on `b56d7f5f`, a merge whose tree is main `a1e28d8b`'s exactly (`git diff a1e28d8b b56d7f5f` is empty).
The head's only production change against main is `packages/pi-envoy/extensions/envoy.ts`.
The rules are the architect's [e1808e50](dispatch://INFRA-9352/comment/e1808e50-e409-4a4a-8fac-2ac61aea65a9).

Every run is in the pod, in a fresh tree of 9fa77274 with `bun install --frozen-lockfile`, one run at a time.
"Main's" means the same tree with main `a1e28d8b`'s `envoy.ts` swapped in, the only file that differs.

## (1) The real extension, at the head and with main's

`hub/tester-real-switch.ts` runs the real pi-envoy extension with Bun's fetch and timers, a local nats-server, and a stand-in listener.
The stand-in now keeps each session's interest row as the listener does: a registration answered 200 adds its topics, an unsubscribe removes its topics, and `GET /v1/interests/<session>` answers the row, or 404 for none.
Logs: `hub/real-9fa77274/{head,main}/*.out`; every probe exits 0 in both passes.

| Probe | At the head | With main's |
| --- | --- | --- |
| switch-own, `new` and `resume` | B's first registration carries none of A's own; A's return registers TA and not TB | B carries TA; A's return carries TB too |
| role fork | B registers RT and not TA | B registers RT and TA |
| wire, `new` and `resume` | B carries no T; A's return registers T, which A's row holds | the same |
| 503 replay, `new` and `resume` | the tool answers `added` with the registration error; neither B nor A's return carries T | the same |
| replay answered 200 | B carries no T; A's return carries T | B carries T; A's return carries T |
| tool-aba and tool-switch-403, `new` and `resume` | the queued tool answers `added []` with "the host left the session this registration was for before it was sent"; the topic is never registered, and a later registration does not carry it | the same |
| tool-aba and tool-403 with no switch (controls) | added, and refused with a 403, as asked | the same |
| rowfail (new), `new` and `resume`: the first 2 reads of A's row on the return answer 503 | A's return registers T, once, just after the third read succeeds | A's return registers without T, and no registration carries T within 20 s |
| emptytranscript (new), `new` and `resume`: every entry of A's visit is dropped, so A's file is empty and only A's row holds TA | B carries no TA; A's return reads A's row and registers TA | B carries TA; A's return carries TA |

The 503 replay, tool-aba and tool-switch-403 match main, as e1808e50 moves them to part 2's list.

In the wire and rowfail probes, A's file names T only in its consumer snapshot (`envoy-consumer-state`), and A's row holds T; a second run of both probes at each build (`hub/entries-9fa77274/`) gave the same outcomes.
In my wire probe B carries no T with main's code either, so the probe does not tell the builds apart; the PR's wire rows do (they fail with main's).

## The recovery rules, each removed (`hub/run-mut-9fa7.sh`)

e1808e50 asks for one row for each recovery rule, each failing without its rule.
I removed each rule from the head's `envoy.ts` in turn:
- **(a) removed:** the opening recovers only when the transcript is not empty (`|| visitedSessions.has(host)` dropped);
- **(b) removed:** `const undecided = false`, so an unknown row read neither keeps the snapshot's subjects nor reads again.

| Run | PR row for (a) | PR row for (b) | My emptytranscript | My rowfail |
| --- | --- | --- | --- | --- |
| head | pass | pass | A's return carries TA | A's return carries T |
| (a) removed | **fail** | pass | **A's return registers without TA** | carries T |
| (b) removed | pass | **fail** | carries TA | **no registration carries T** |

The PR's rows are "a return to a session whose transcript is empty registers the topics its row holds" and "a return whose read of its row fails registers the topics of its session file's delivery clocks with those clocks, … and registers the topics its row holds once a later recovery completes".
Each fails only without its own rule, and so does each of my probes.
Logs: `hub/mut-9fa77274/`.


## (2) The PR's rows

`hub/run-pr-9fa7.sh`, logs `hub/pr-9fa77274/`:

| File | At the head | With main's |
| --- | --- | --- |
| `extensions/registration-retry.test.ts` | 84 of 84 pass | 76 pass, 8 fail |
| `src/registration-state.test.ts`, `src/role-topics.test.ts`, `extensions/heartbeat-registration.test.ts` | 126 of 126 pass | not run |
| `extensions/envoy.test.ts` | 1,263 pass, 4 skipped | not run |

The 8 rows that fail with main's are f09d4197's goal rows: switch-own with both reasons, the role fork, the wire topic with both reasons, the first visit in a row-read wait, the private stream subject, and the hold that ends at the switch.
The two recovery-rule rows pass with main's, because main's in-process set keeps the topics; the mutants above show each needs its rule at the head.


## (2) My rows

The rebuilt head's test file no longer has the helpers my rows used, so I ported them (`hub/tester-rows-9fa7.ts`).
The port defines the few constants and helpers 6c2c29d1's file had, and patches my copy of the head's `withToolTopics` alone so a row can start the host itself and answer claims by a function (`hub/splice-rows-9fa7.py`).
The rows then run spliced into a copy of the head's `registration-retry.test.ts`, at the head and with main's (`hub/run-rows-9fa7.sh`, logs `hub/rows-9fa77274-all/` and, for row 1 after a missing constant, `hub/rows-9fa77274/`).

| Row | At the head | With main's |
| --- | --- | --- |
| 1, both cases | pass: the role's topic followed, the frame stored 30 s on shown | the same |
| 2, both cases | fail: `{followed: true, shown: 0}`, against the row's `{followed: true, shown: 1}` | fail: `{followed: false, shown: 0}` |
| 2c | pass | pass |
| 3a, both cases | pass | pass |
| 3b, both cases | pass | pass |
| 4, the refused case | fail: A's return registers T again; no notice | the same |
| 4, the control | pass | pass |
| 6b, the returned case | fail: the claim answered after A->B->A is taken | the same |
| 6b, the control | pass | pass |
| 8r, three cases | pass | pass |
| 8r, granted after the fork and return | fail: the granted claim moves the role | the same |

Every row gives the head's and main's builds the same outcome but row 2, where the head keeps following the cold file clock's topic and main does not; neither shows the frame.
The rows that fail encode outcomes from before e1808e50, which now go to main's.
The port may differ from 6c2c29d1's helpers in how a row's frame is delivered, so row 2's `shown: 0` at both builds does not show a regression.


## (3) The differential harness at this head

I ran the harness from `scratch/INFRA-9352-differential` (`bf6ec2bb`) over the head: its files laid onto the 9fa77274 tree, in the pod with Bun (`hub/run-harness-9fa7.sh`, logs `hub/harness-9fa77274/`).
Its main build (`test/main-build/`) equals main `a1e28d8b`'s three files byte for byte.

| Run | Result |
| --- | --- |
| the named rows (`extensions/role-differential.test.ts`) | 47 of 47 pass |
| seed 1, 400 sequences in 10 parts | 400 of 400 pass: no unexplained difference |
| seed 2, 400 sequences in 10 parts | 400 of 400 pass: no unexplained difference |

A second pass of both seeds with `ROLE_DIFFERENTIAL_RESULTS` set (`verdicts/seed{1,2}.jsonl`) records, for each seed, 400 sequences with 0 unexplained, 0 named and 0 refused answer events; this matches the implementer's report at its final bytes.


## (4) and (5): the reviewer's orders in the harness

I wrote each order the harness's events can express as a scenario, ran it against both builds, and read the harness's own verdict (`hub/tester-differential.test.ts`, logs `orders.log` and `orders2.log`).
Order (3) of the second message needs a third session and a move no session event announces; the harness has neither, so I did not run it.
"approx" marks an order the events only come near.

| Order | Differences the harness cannot explain | What differs |
| --- | --- | --- |
| first message (4a): U's registration held, A left, 503 while away, return with the row read held, frame on U | none | the frame's outcome is the same in both builds |
| first message (4b): the 503 on A before the switch, then the same | none | the same |
| first message (5): the clock order of `6c2c29d1` | none | none at any step |
| first message (5): the fenced-403 order of `6c2c29d1` | none | none at any step |
| second message (1) approx: A and B subscribe T, B claims R (which names T), return to A with A's row read held, reconnect, an older T frame | **8** | during the wait the head follows only `agent(A)` and registers `A: agent(A)`; main keeps and registers A's own T; the older frame is `not shown, received, done` in both |
| second message (2) approx, with A and B swapped: B's opening row read held, B subscribes T (R's, not held), accepted, read released, B left and returned | **7** | on B's return the head unsubscribes `B: T` and registers B without T; main keeps T |
| second message (4): U's subscribe meets a 503, A left, return with the row read held, reconnect | none | only B's first registration (f09d4197's class) |
| second message (5) approx: B owns U, a return to B inside A's read wait, the held reads then fail | none | only A's follows during the wait, which the class explains |
| second message (6) approx: the unheld 409-self opening, a removal of T, B's read held, back to A, the holder read fails | **4** | the head follows T again at the return and registers `A: T agent(A)`; main leaves T removed |
| second message (7): A owns U, A left, return with the row read held, subscribe U again | **1** | the tool answers `Subscribed: U` at the head and `Subscribed: (none new)` with main's; both register and follow U |

Controls, each the same order with one step changed:
- **(1)** without B's claim of R: no unexplained difference. With the claim but A's row read known on the return: none either.
- **(2)** with U, which no role names, in place of T: none. With B's opening read known: none.
- **(6)** with no removal: none. With the removal but the holder read known: 1, the head following T again at the return step alone, and both builds alike from the next step.

So (1) needs B's claim and A's held read together; (2) needs a role-named topic and B's held opening read together; and (6) shows the removed T coming back at the return whatever the holder read, and staying when that read fails.


## Findings

e1808e50 allows one difference from main, f09d4197's, and the main-shared outcomes it names; every other difference is a regression to fix.
The harness's seeds draw none, but four of the reviewer's orders show one each. The controls of 1 and 2 without their key steps show none; 3's control with the holder read known still shows the return step's difference; 4 has no control:

1. **A's own T is dropped during a held return read after B claimed R (second message, 1).** While A's row read is held, the head follows only `agent(A)` and registers `A: agent(A)`; main keeps A's own T. Both builds agree once the read is answered.
2. **A role-named topic a session subscribed during its held opening read leaves its row on its return (second message, 2, with A and B swapped).** The head sends `unsubscribe B: T` and registers B without T; main keeps T.
3. **A removed T comes back on the return to the unheld 409-self opening (second message, 6).** The head follows T at the return, and registers `A: T agent(A)` when the holder read fails; main leaves T removed.
4. **The tool answers "added" for a topic the session already owns, during its return's held read (second message, 7).** `Subscribed: U` at the head, `Subscribed: (none new)` with main's; both follow and register U.

The other orders, the real-extension set, the PR's rows, the recovery-rule mutants and both seeds show no difference that e1808e50 does not allow.

