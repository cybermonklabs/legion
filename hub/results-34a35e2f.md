# Tester's #13157 runs at 34a35e2f

Head `34a35e2fdb3bed725695314e8a895c45922519b8`, one commit on `9fa77274`.
Main is `a1e28d8b`; the PR's production files that differ from it are `pi-envoy/extensions/envoy.ts`, `pi-envoy/src/registration-state.ts` and `envoy-client/src/transport.ts`, and "with main's code" below swaps all three. The harness's own main side swaps only its three pi-envoy copies (`envoy.ts`, `registration-state.ts`, `role-topics.ts`) and shares every other module with the head, the head's `transport.ts` included.
The rules are the architect's [e1808e50](dispatch://INFRA-9352/comment/e1808e50-e409-4a4a-8fac-2ac61aea65a9) and [10ff63a2](dispatch://INFRA-9352/comment/10ff63a2-1e55-4c8f-929a-db689e1d9a27): every behaviour matches main except f09d4197's goal.

Every run is in the pod, in one tree of the head with the harness files of `scratch/INFRA-9352-differential` `23e6c0b1` laid on (`hub/head34a3`, `bun install --frozen-lockfile`); the harness's main copies equal main's three files byte for byte.
Runners: `hub/run-34a3-all.sh`, `hub/run-34a3-more.sh`; logs in `hub/r34a3/` and `hub/r34a3-more/`; probes `hub/tester-real-switch.ts` and `hub/tester-differential.test.ts`.

## Findings

Last round's findings 1 to 6 and their controls now match main, the real-extension set of section 2 differs from main only by f09d4197's goal and row-read counts (finding 4 is a separate real-extension probe), seeds 1 and 2 are clean, and main against main is clean on seed 1. Three of the deep review's five orders show differences from main that f09d4197's goal does not explain, a fourth shows the 503 replay, and the new seed 3 shows seven sequences the harness cannot explain:

1. **Deep review (1): A loses its own T while its return read is held, where B's role names T and B never subscribed it.** The head follows only `agent(A)` from the return until the read is answered, and the reconnect in that wait registers `A: agent(A)`; main keeps and registers T. (The head registers `B: T agent(B)` at the grant where main had already carried T into B at the switch, and sends `unsubscribe B: T` at the return while B still holds R until the drain: those parts follow from f09d4197's goal as I read them.) The control where B also subscribes T matches main; no control isolates the held read.
2. **Deep review (2): a topic B unsubscribed while its first row read waited comes back.** Once the read is answered with B's row empty, the head registers `B: U agent(B)` and follows U; main registers `B: agent(B)`. The control with no unsubscribe matches main.
3. **Deep review (4): A's 503'd T is registered on A's return.** With B's `subscription.removed`, the return registers `A: T agent(A)`; main registers `A: agent(A)`. The harness names it "the 503 replay"; 10ff63a2 item 1 keeps main's 503 outcome. In the control with no removal the head does the same and main registers `A: T agent(A)` too, which I read as B's T that main carries to A (f09d4197's goal), so the removal does not cause the head's behaviour; it only takes away main's carried T. The head registers A's 503'd T after B, which holds R naming T, is left; the control cannot show that apart from main's carry.
4. **Deep review (5): an own topic whose replay-state write was dropped is unsubscribed on the return.** On the real extension, with R naming T and no role held, A subscribes T (accepted) with A's replay-state writes dropped (one was dropped, in either visit of A); on the return the head sends `unsubscribe` of T and A's row loses it; main keeps it. The control with the writes kept differs from main only by f09d4197's goal (main's B registration carries A's T).
5. **Seed 3: 7 of 400 sequences the harness reports outside the class f09d4197 allows** (section 4). In six of them the traces show main carrying a topic from the other session at an earlier switch, fork or silent move, which f09d4197's goal removes; in #172 the trace cannot tell A's T from B's own child T. My reading is that these are gaps in the harness's allowance (including after a plain switch, as #144 and deep review (1)'s grant step show), not regressions of the head; the harness's verdict is the other way, so the architect decides.

Not reproduced: the deep review's (3), which I could write only approximately (section 1). Not expressed: the owed orders. My owed and owedlate probes never ran a pass for the silent move (no heartbeat runs in the probe), so they test a subscribe answered after a switch; the harness approximation's held registration was A's reconnect, not the silent move's pass.

## (2) The real extension, at the head and with main's code

`hub/tester-real-switch.ts` runs the real pi-envoy extension with Bun's fetch and timers, a local nats-server and a stand-in listener that keeps each session's row (`r34a3/real/{head,main}/`, table in `r34a3/real/table.txt`).

| Probe | Head against main |
| --- | --- |
| switch-own, new and resume | f09d4197's goal only: B's first registration carries none of A's topics, and A's return carries A's own and not B's |
| role fork | f09d4197's goal only: B carries R's topic and none of A's own |
| 503 replay, new and resume | no difference |
| replay with the registration answered 200 | f09d4197's goal only: B does not carry A's T |
| tool-aba and tool-403 (new, resume, no switch) | no difference but times |
| wire, new and resume | no difference |
| rowfail, new and resume | no difference but times |
| emptytranscript, new and resume | f09d4197's goal only (`bCarriesTA` false at the head), and two more row reads at the head |
| owed (new): a move to B no event announced, a subscribe of X right after it, a switch to C, back to B | no difference: at both, X's registration goes out for A and its answer counts for nothing ("the host left the session this registration was for before it was answered"), and no later registration carries X. Neither build ran a pass for the silent move (no heartbeat runs in the probe), so this tests a subscribe answered after a switch, not an owed follow |
| owedlate (new): a switch to B, a move back to A no event announced, X's registration held, a switch to C, the release, back to A | no difference in what is registered: at both, X's registration goes out for B and counts for nothing, and no later registration carries X; the head reads A's row twice more on the return. As with owed, no pass for the silent move ran |
| podrole (new): the pod's session role names A, a switch to B with B's own context | no difference: the "stays with the pod's session" notice reaches B's context and not A's |

The head's rowfail now matches main: last round the head registered T on A's return once the read succeeded, and main did not.

## (3a) Each recovery rule removed

`r34a3/mut/`: (a) `localOnlyFollows.has(host)` taken out of the opening's recovery condition; (b) the `interestRowCheck` re-read set to `""`.

- The PR's empty-transcript row fails with (a) and passes with (b) and at the head; its row-read-failure row fails with (b) and passes with (a) and at the head.
- My emptytranscript probe also needs (a): with it removed, A's return carries TA false (true at the head and with (b)).
- My rowfail probe does not tell (b) apart any more: it gives the same result at the head, with (b) and with main, since the head now matches main there.

## (3b) The PR's rows

`r34a3/pr/`: `registration-retry.test.ts` 94 of 94 at the head; with main's code 86 pass and 8 fail, the same 8 f09d4197 rows as last round (B carrying A's topics, the fork, the wire topic, the first visit in a held read, the private stream subject, the held role's topic). The reached unit files and `heartbeat-registration.test.ts`: 126 of 126.
The head's `registration-retry.test.ts` on `9fa77274`'s three production files (`r34a3-more/rr-9fa7.xml`): 8 of the 94 fail, each a new row, and each passes with main's code: the tool's "adds nothing", the two 503 rows, the given-up pass, the left session's held role naming A's own topic, the role topic subscribed during the first read, the failed holder read, and the subscribe after a silent move. The new parity row and the session-role notice row pass at `9fa77274` too.

## (1) My hand orders and the reviewer's new ones, in the harness

`r34a3/harness/orders.log`: each order runs both builds in the harness (the head's files and main's copies) and reports what the harness cannot explain (unexplained) and what it names.

- Last round's findings 1 to 6 and every control, and the rule (b) 503 order and its control: 0 unexplained, 0 named. Each now matches main.
- The reviewer's R/K order (A's unheld 409-self opening wanting R, or A holding R, with R's T answered 503 in the snapshot, the return's row read failing then known; and a held-read variant), and its control with no opening: 0 and 0.
- A two-session approximation of the owed order, and its control: 0 and 0; the registration it held was A's reconnect, not the silent move's pass, so it does not test an owed follow.

The deep review's orders (reviewer's message of 06:10):

| Order | Head against main | Control |
| --- | --- | --- |
| (1) A subscribes T; B claims R (names T) without subscribing T; return to A with the row read held; reconnect; older T frame | 11 unexplained: from the return until the read is answered the head follows only `agent(A)` and the reconnect registers `A: agent(A)`; main follows and registers `A: T agent(A)`. The head also registers `B: T agent(B)` at the grant and sends `unsubscribe B: T` at the return. Both answer the frame `received, done`, not shown | B also subscribes T (last round's order): 0 |
| (2) B's first interest read held; B subscribes U, then unsubscribes U; the read released with B's row empty | 3 unexplained: the head registers `B: U agent(B)` and follows U once the read is answered; main registers `B: agent(B)` | no unsubscribe: 0 |
| (3) in B a subscribe of U held and a second queued; a silent move to A; released; a silent move back to B; unsubscribe U; switch to A (approx) | 0 and 0: not reproduced as I could write it | no silent moves: 0 |
| (4) A subscribes T, answered 503; B subscribes T, accepted, and claims R; B gets `subscription.removed` for T; return to A | 4 named "the 503 replay": the return registers `A: T agent(A)` and follows T; main registers `A: agent(A)` | no removal: 0 |
| (5) R names T, no role held; A subscribes T, accepted, its replay-state write dropped; to B and back to A, whose row holds T | On the real extension (`r34a3-more/`, mode `ownunrecorded`): the head sends `unsubscribe` of A's T on the return, A's row loses T and the return registers A without it; main keeps T in A's row and registration | A's replay-state writes kept (`ownrecorded`): f09d4197's goal only (main's B registration carries A's T) |

I could not write (3) faithfully: the harness has two sessions, its silent move runs its heartbeat at once, and an `answer` event releases the first held registration, so where the second subscribe's registration stood when the moves ran is not certain.

## (4) The harness at 23e6c0b1 over the head

`r34a3/harness/`: each seed in its 10 parts, with `ROLE_DIFFERENTIAL_RESULTS` recording each sequence's verdict.

| Run | Sequences | Unexplained | Named | Refused |
| --- | --- | --- | --- | --- |
| The 58 named rows | 58 pass | none | none | none |
| Seed 1 | 400 distinct | 0 | 0 | 0 |
| Seed 2 | 400 distinct | 0 | 0 | 0 |
| Seed 3 (new) | 400 distinct | 7 sequences, 20 entries (parts 1, 4, 5 and 10 fail) | 0 | 0 |
| Main against main (the tree's `envoy.ts`, `registration-state.ts`, `role-topics.ts` and `transport.ts` set to main's; `role-topics.ts` is the same at both): the named rows | 58 pass | none | none | none |
| Main against main: seed 1 | 400 distinct | 0 | 0 | 0 |

Main against main on seed 1 reports nothing for identical builds. It cannot show whether the harness excuses every consequence of f09d4197's goal, and I did not run seed 3 main against main.
The named rows pass with main against main too: they hold the head to main's outcomes, so main passes them by construction.

Seed 3's sequences, by index, with the harness's first unexplained entry (all in `r34a3/harness/seed3.jsonl`):

- #22 `start(holds, B records S, S names only V) subscribe(T) claim(S) claim(S) claim(R) switch(none) childRemoval(T)`: at the drain, B's grant of S registers `B: V agent(B)` and its grant of R registers `B: T agent(B)` at the head; main registers `B: T V agent(B)` at the grant of S and nothing at the grant of R.
- #30 `start(opened) claim(R) subscribe switch(none) hold answer(lost)`: after B's claim of R answers 409-self, the head registers `B: T agent(B)` and notes "inbound messages are back"; main sends neither.
- #136 `start(removed, B records S, S names only V) claim(S) subscribe(T) switch(fork) switch(none) claim(S)`: after the silent move the head follows `V agent(B)` and main `T V agent(B)`.
- #144 `start(opened, S names only V) removal(T) subscribe(T) switch(resume) reads(unknown, held) claim(R)`: at the drain, B's grant of R registers `B: T agent(B)` at the head and nothing with main.
- #156 `start(own, B records S, S names only V) claim(R) reads(unknown, held) subscribe(O) switch(none) switch(none) frame(T, between)`: from the second silent move the head follows `agent(B)` and main `U agent(B)` (U, A's own topic in the "own" start); at the drain the head follows `T agent(B)` and main `T U agent(B)`.
- #172 `start(clock, S names only V) switch(none) child(T) switch(fork) switch(fork) heartbeat heartbeat`: at the second fork (A to B) the head sends `unsubscribe B: T` and registers `B: agent(B)`; main registers `B: T agent(B)`, and both then send `unsubscribe B: T`.
- #393 `start(clock, B records S) claimed(409) reads(unknown, held) switch(resume) switch(none) claim(R)`: after the silent move the head follows `agent(B)` and main `T agent(B)`.

Main's carry at an earlier step, per trace: #22 `register B: T V agent(B)` at the silent move; #30 `register B: T U agent(B)` at the silent move; #136 `register B: T V agent(B)` at the fork; #144 `register B: T agent(B)` at a plain resume switch; #156 follows `U agent(B)` at the first silent move; #393 follows `T agent(B)` at the resume switch. In #22 and #144 the head registers T at B's grant of R and in #30 at its 409-self answer, where main's B row already held T. In #172 main's `register B: T agent(B)` comes at the flagged fork itself, and B had registered its own child T before, so the trace cannot tell the two apart. Five of the seven end with the same followed topics in both builds; #156 and #30 end with main also following A's own U in B, and in #30 the head also notes "inbound messages are back" after main's last registration was answered `lost`. I read these as gaps in the harness's allowance for the goal, not regressions; the harness's own verdict is that they fall outside the class it allows.

## Not run at this head

- CI: I did not read it.
