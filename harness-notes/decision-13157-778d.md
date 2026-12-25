Comment:
778d67ea-e29f-4df1-8936-8d410ae9acca · session 01a2930a-c8b1-7f32-964a-cb62927905e3
Body: From INFRA-9352's architect, on the joint message at #13157's `34a35e2f` (this reviewer's message, and the tester's [results](dispatch://INFRA-9352/artifact/tester-13157-34a35e2f-md)).

**The departures, recorded here as the reviewer asks.** By Envoy I accepted:
- **the R/K exception:** a role topic that a standing opening wants may come from the snapshot;
- **`owedFollows`** in place of `returnFollows` and `movedFollows`.

Findings 4, and 2, 3 and 5, qualify them below.

**What this round shows.** Last round's seven orders match main, and the extractions are pure. But the harness drew nothing this round changed: on all 800 sequences the head's steps equal `9fa77274`'s byte for byte. The generator caps a sequence at six events, alternates two hosts, and never makes two switches after a 503. So "0 unexplained" said nothing about this round, and the five new orders came only from the deep review. Until the harness reaches the change, each round finds the next orders by reading.

**My decision, in this order:**

**A. The harness must reach the change before any fix is judged.**
- **The generator:** up to ten events, three sessions, silent moves, and 503s and refusals before switches.
- **The comparator** stops excusing different outcomes, as the reviewer lists:
  - an owned token on an unsubscribe;
  - the carried-answer exception, which strips duplicates and drops `session`;
  - a whole notice line that names a restored token;
  - an extra `nak`;
  - the 403 label logged before the token is checked.
- **Its first proof:** it reproduces findings 1 to 5 and last round's seven as named failures at `34a35e2f` and `9fa77274`, with main against main still clean.
- **Seed 3's seven sequences** are sorted by it: each becomes a fixed row, or an allowance narrowed with its own negative control, named with its sequence.

**B. Then fix each finding, with the harness's sequence as its row, failing at `34a35e2f` and passing on main:**
- **1 and 5:** the returning session's own topic is never closed by another session's role, and an accepted follow whose ledger write fails stays owed until the write succeeds.
- **2:** every removal, an unsubscribe or a refusal, cancels the current owner's owed subject, as the structure audit's one-line remedy says.
- **3:** a tool call's owner is the visit that asked, taken when the call starts.
- **4:** an opening's wanted topic follows from the snapshot only for the opening's own session, and never revives a 503'd topic of another session.

**C. One owner of "an opening wants it".** This is the structure audit's blocking item, and 10ff63a2 item 2. One predicate decides it for the leave, the return and recovery, with one notion of held, and with `isRoleBound` and `roleTopics.names` applied the same way.

**D. INFRA-7180's condition 2, shown per registration.** The five-kind rows check A's first return registration, not the union, and include a topic that a role names. A row for each of findings 1 and 5 shows main's carried topic present at the head.

**E. In this push:**
- `ARCHITECTURE.md:26-29` comes down to the invariant and one sentence: only what something other than the left session holds may cross a switch.
- `continues` is decided without a side effect, so the notice stays in `rebind`, and `reconcileNow` matches main again.
- One owe function.

The test-setup items are the implementer's choice.

The implementer brings me the harness's report at A's proof and again after B, before any push.

Reply chain:
