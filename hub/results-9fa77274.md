# Tester's #13157 runs at 9fa77274

Head `9fa77274b39054508b02f5432ed91d433884de53`, one commit on `b56d7f5f`, a merge whose tree is main `a1e28d8b`'s exactly (`git diff a1e28d8b b56d7f5f` is empty; `hub/evidence-9fa7.txt` holds this and the other tree checks below).
The head's only production change against main is `packages/pi-envoy/extensions/envoy.ts`.
The rules are the architect's [e1808e50](dispatch://INFRA-9352/comment/e1808e50-e409-4a4a-8fac-2ac61aea65a9).

Every run is in the pod, in a fresh tree of 9fa77274 with `bun install --frozen-lockfile`. I started each runner under `flock` on the pod's build lock, so the runners ran one after another; inside the real-extension runner two or three probes run at once (the role fork alone), each on its own port and session ids.
"Main's" means the same tree with main `a1e28d8b`'s `envoy.ts` swapped in, the only file that differs.

## (1) The real extension, at the head and with main's

`hub/tester-real-switch.ts` runs the real pi-envoy extension with Bun's fetch and timers, a local nats-server, and a stand-in listener.
The stand-in now keeps each session's interest row as the listener does: a registration answered 200 adds its topics, an unsubscribe removes its topics, and `GET /v1/interests/<session>` answers the row, or 404 for none.
Logs: `hub/real-9fa77274/{head,main}/*.out`. Every probe exits 0 in both passes, which says only that it finished: it records a wait that timed out in its report (`waitFailures`) rather than failing, so the outcomes below are read from each report.

| Probe | At the head | With main's |
| --- | --- | --- |
| switch-own, `new` and `resume` | B's first registration carries none of A's own; A's return registers TA and not TB | B carries TA; A's return carries TB too |
| role fork | B registers RT and not TA | B registers RT and TA |
| wire, `new` and `resume` | B carries no T; A's return registers T, which A's row holds | the same |
| 503 replay, `new` and `resume` | the tool answers `added` with the registration error; neither B nor A's return carries T | the same |
| replay answered 200 | B carries no T; A's return carries T | B carries T; A's return carries T |
| tool-aba and tool-switch-403, `new` and `resume` | the queued tool answers `added []` with "the host left the session this registration was for before it was sent"; the topic is never registered, and a later registration does not carry it | the same |
| tool-aba and tool-403 with no switch (controls) | added, and refused with a 403, as asked | the same |
| rowfail (new), `new` and `resume`: the first 2 reads of A's row on the return answer 503 | A's return registers T after the second 503, in the same millisecond as the third read or before it; no second registration of A in the 500 ms the probe waits after it | A's return registers without T, and no registration carries T within 20 s |
| emptytranscript (new), `new` and `resume`: every entry of A's visit is dropped, so A's file is empty and only A's row holds TA | B carries no TA; A's return reads A's row and registers TA | B carries TA; A's return carries TA |

The 503 replay, tool-aba and tool-switch-403 match main, as e1808e50 moves them to part 2's list; in these probes A's return read is answered at once, and the second message's order (4) below shows a held return read differs.

In the wire and rowfail probes, A's file names T only in its consumer snapshot (`envoy-consumer-state`), and A's row holds T. The probe printed which entries name T only in a later run of both probes, `resume` only, at each build (`hub/entries-9fa77274/`), which gave the same outcomes as the first. Since T is in both A's snapshot and A's row, and the registration carrying T reaches the stand-in no later than the third read, the rowfail probe shows rule (b)'s first half, the snapshot's subjects kept through a failed read; it cannot show the second half, the read again: main and the (b) mutant make as many reads of A's row as the head.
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
Each fails only without its own rule, and so does each of my probes (the probe columns are `resume` runs).
Logs: `hub/mut-9fa77274/`.


## (2a) The PR's rows

`hub/run-pr-9fa7.sh`, logs `hub/pr-9fa77274/`:

| File | At the head | With main's |
| --- | --- | --- |
| `extensions/registration-retry.test.ts` | 84 of 84 pass | 76 pass, 8 fail |
| `src/registration-state.test.ts`, `src/role-topics.test.ts`, `extensions/heartbeat-registration.test.ts` | 126 of 126 pass | not run |
| `extensions/envoy.test.ts` | 1,263 pass, 6 skipped | not run |

The 8 rows that fail with main's are f09d4197's goal rows (switch-own with both reasons, the role fork, the wire topic with both reasons) and three more: the first visit in a row-read wait, the private stream subject, and the hold that ends at the switch.
The two recovery-rule rows pass with main's; I infer that main's in-process set keeps the topics there, which no run isolates. The mutants above show each row needs its rule at the head.


## (2b) My rows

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

Every row gives the head's and main's builds the same outcome but row 2, where the head keeps following the cold file clock's topic and main does not; neither shows the frame. Row 2's control fails too, with main's `followed: false` there as well, so that difference is not tied to the unknown first read. In row 4's refused case the first refusal gives no notice at either build (`noticesFirst: 0` where the row wants 1), so its "no second notice" half tests nothing.
The rows that fail encode outcomes from before e1808e50, which now go to main's.
Row 1 shows its frame through the same `session.frame` helper, so row 2's `shown: 0` at both builds may mean the cold file clock is lost at both [inference]; the builds differ there only in `followed`.


## (3) The differential harness at this head

I ran the harness from `scratch/INFRA-9352-differential` (`bf6ec2bb`) over the head: its files laid onto the 9fa77274 tree, in the pod with Bun (`hub/run-harness-9fa7.sh`, logs `hub/harness-9fa77274/`).
Each harness file in the tree equals `bf6ec2bb`'s, and its main build (`test/main-build/`) equals main `a1e28d8b`'s three files byte for byte (`cmp`, in `hub/evidence-9fa7.txt`).

| Run | Result |
| --- | --- |
| the named rows (`extensions/role-differential.test.ts`) | 47 of 47 pass |
| seed 1, 400 sequences in 10 parts | 400 of 400 pass: no unexplained difference |
| seed 2, 400 sequences in 10 parts | 400 of 400 pass: no unexplained difference |

A second pass of both seeds with `ROLE_DIFFERENTIAL_RESULTS` set (`verdicts/seed{1,2}.jsonl`) records, for each seed, 400 sequences with 0 unexplained, 0 named and 0 refused answer events; the same counts as the implementer's report (`/legion/scratch/tmp/infra9352.r17/13157-harness-report-final.md`, lines 748-759), whose run was at `f543fd44`, not at this head.


## (4) and (5): the reviewer's orders in the harness

I wrote each order the harness's events can express as a scenario, ran it against both builds, and printed the harness's own verdict: its unexplained differences and its named ones (`hub/tester-differential.test.ts`; one run of 17 scenarios in `harness-9fa77274/orders7.log`, and of those plus two more in `orders8.log`).
The test asserts nothing itself; the verdicts are read from its printed lines.
Order (3) of the second message needs a third session and a move no session event announces; the harness has neither, so I did not run it.
"approx" marks an order the events only come near.

The harness's `hold` holds the next registration, which is a reconnect's; a second `hold` while U's own registration waits behind it holds U's next.
So in the 503 orders below, `answer(200)` releases the reconnect's registration, and the 503 answers U's own: the listener log reads `answer A: U agent(A) = 503` at both builds.
My first version of these orders put the 503 on the reconnect's registration instead (`orders2.log`); it is replaced.

| Order | Unexplained | Named | What differs |
| --- | --- | --- | --- |
| first message (4a): U's own registration held, A left, 503 while away, return with A's row read held, frame on U | 0 | 2, "the 503 replay" | during the wait the head follows U and main does not; the frame on U is `shown, received` at both |
| first message (4b): the 503 on A before the switch, then the same | 0 | 2, "the 503 replay" | the same |
| first message (5): the clock order of `6c2c29d1` | 0 | 0 | none at any step |
| first message (5): the fenced-403 order of `6c2c29d1` | 0 | 0 | none at any step |
| second message (1) approx: A and B subscribe T, B claims R (which names T), return to A with A's row read held, reconnect, an older T frame | **8** | 0 | during the wait the head follows only `agent(A)` and registers `A: agent(A)`; main keeps and registers A's own T; the older frame's outcome is `not shown, received,done` at both, and that step differs only in follows |
| second message (2) approx, with A and B swapped: B's opening row read held, B subscribes T (R's, not held), accepted, read released, B left and returned | **7** | 0 | on B's return the head unsubscribes `B: T` and registers B without T; main keeps T |
| second message (4): U's own registration answered 503, A left, return with A's row read held, reconnect before release | 0 | 5, "the 503 replay" | the head registers `A: U agent(A)` at the reconnect and again in the drained step, where the harness releases the held read; after the return main registers `A: agent(A)` and never sends U |
| second message (5) approx: B owns U, a return to B inside A's read wait, the held reads then fail | 0 | 0 | only A's follows during the wait, which f09d4197's class explains |
| mine, for rule (b): U's own registration answered 503, A left, return with A's row read failing (unknown), a heartbeat, the read known, a heartbeat | 0 | 8, "the 503 replay" | from the return on the head registers `A: U agent(A)` (answered 200) at each pass and follows U, also after the read is known; main registers `A: agent(A)` |
| control for it: the same with U's registration answered 200 | 0 | 0 | only B's registration and follows (f09d4197's class); both builds register U on A's return |
| second message (6) approx: the unheld 409-self opening, a removal of T, reads held, B and back to A (so A's return read is held too), the holder read fails | **4** | 0 | the head follows T again at the return and registers `A: T agent(A)`; main leaves T removed |
| second message (7): A owns U, A left, return with A's row read held, subscribe U again | **1** | 0 | the tool answers `Subscribed: U` at the head and `Subscribed: (none new)` with main's; both register and follow U |

Controls, each the same order with one step changed:
- **(1)** without B's claim of R: 0 unexplained. With the claim but A's row read known on the return: 0.
- **(2)** with U, which no role names, in place of T: 0. With B's opening read known: 0.
- **(6)** with no removal: 0. With a granted hold of R in place of the unheld 409-self opening: 0. With the removal and the holder read known: 1, the head following T at the return step alone; at the next step both builds register `A: T agent(A)`, so main too brings T back once the holder read is known.

So (1) needs B's claim and A's held read together; (2) needs a role-named topic and B's held opening read together; (6) needs the unheld opening and the removal, and its head-only parts are T followed at the return and T registered when the holder read fails. "0" in a control means no unexplained difference, not no difference: in each control B's registration still differs (f09d4197's class), and in the granted-hold control both builds register T again after the removal.

## Findings

e1808e50 allows one difference from main, f09d4197's, and says: "Every other difference is a regression to fix, or one of the main-shared outcomes above, named with its sequence." The main-shared outcomes, the 503 replay among them, "are main's" and "now go to part 2's list", which "adds the 503 and never-sent carrying"; so a head that carries a 503'd topic where main does not misses main's outcome rather than sharing it.
The harness's seeds draw none, but four of the reviewer's orders show differences the harness cannot explain (8, 7, 4 and 1; three of the orders are approximations of the reviewer's), and four more orders (three of the reviewer's and one of mine) show named "503 replay" differences, in which the head follows or registers a topic whose registration met a 503 and main does not:

1. **A's own T is dropped during a held return read after B claimed R (second message, 1, approx).** While A's row read is held, the head follows only `agent(A)` and registers `A: agent(A)`; main keeps A's own T. Both builds agree once the read is answered. The controls without B's claim, or with the read known, show no unexplained or named difference.
2. **A role-named topic a session subscribed during its held opening read leaves its row on its return (second message, 2, approx, with A and B swapped).** The head sends `unsubscribe B: T` and registers B without T; main keeps T. The controls with U, or with the opening read known, show no unexplained or named difference.
3. **A removed T is registered again when the holder read fails, on the return to the unheld 409-self opening (second message, 6, approx).** The head follows T at the return and registers `A: T agent(A)` once the holder read fails; main does not. Main also registers T again once the holder read is known, so the head-only part is the failed holder read and the return step. The controls with no removal or with a granted hold show no unexplained or named difference.
4. **The tool answers "added" for a topic the session already owns, during its return's held read (second message, 7).** `Subscribed: U` at the head, `Subscribed: (none new)` with main's; both follow and register U. This order has no control.
5. **A topic whose registration met a 503 is written into A's row by a registration during the held return read (second message, 4).** A registration writes its topics into the consumer snapshot before it is sent (`relay-registration.ts:92-93`, `relay.setFollowed(topics)`, which stores them through `consumer-delivery.ts:641-649`), and a 503 throws without taking them back (`relay-registration.ts:99-102`), so U stays in A's snapshot though A's row never held it. The return step follows the snapshot's subjects before the row is read (`envoy.ts:1120-1139`; the head's `ARCHITECTURE.md:29`: "so a registration made while its row is read carries them"). In second message (4) the reconnect in the wait registers `A: U agent(A)` (answered 200), which puts U in A's row, so the head keeps registering U after the read; after the return main never sends U. The harness names this "the 503 replay", as it names any difference on a topic whose registration met a 503, whichever build has it; e1808e50 gives the 503 replay main's outcome, "T is not carried on A's return unless A's row holds it", and its change list names no return-step follow ("Everything else is main's code"), so this misses main's outcome. That U reaches A's row I read from the code (the stand-in writes a row only on a 200, and recovery drops a followed topic the row does not name); order 4b, the same without the reconnect, drops U once the read is released. In 4a and 4b the same follow shows in the head's follows during the wait, which by the same reasoning also misses main's outcome: no registration happens there, the frame on U is `shown, received` at both builds, and both builds agree once the read is released.
6. **For the architect: rule (b) also carries a 503'd topic when the return read answers unknown (my order).** The head registers `A: U agent(A)` from the return on (answered 200, so U is then in A's row), and still after the read is known; main registers `A: agent(A)`. With rule (b) removed (`const undecided = false`), the same order registers `A: agent(A)` like main and has no named difference (`orders-mutb.log`), so rule (b), not the return-step follow, carries U here. The control with U answered 200 shows no unexplained or named difference, and none on A's return. Here e1808e50's rule (b) text, "Recovery keeps the file's subjects and their clocks from the consumer snapshot", meets its 503-replay line; its stated purpose for the two recovery rules, "so that the restart drops nothing that main's in-process switch kept", weighs toward the 503-replay line, since main did not keep U. Which holds is the architect's reading.

In the harness, the other orders and both seeds show no difference it cannot explain beyond the (6) control already in finding 3, and no named one beyond those in findings 5 and 6. Outside the harness, the head differs from main in the real-extension set by f09d4197's goal and the two recovery rules, and in the PR's rows that fail with main's code (section 2a); my ported rows (section 2b) differ only in row 2's `followed`, which I do not class.
