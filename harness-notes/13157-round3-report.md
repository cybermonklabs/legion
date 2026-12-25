# #13157 round 3: decision 2a0e997b's three causes, and 778d67ea items C, D and E

Worktree `/legion/scratch/tmp/infra9352.r17/wfix13157`, detached at `34a35e2f`. It holds my final bytes, and nothing of mine touches it.
Nothing is committed. Nothing of mine is running.
The harness files are HarnessR2's final8 bytes, untracked and unchanged by me: `test/role-differential.ts` `06c60b37…` and `extensions/role-differential.test.ts` `df1d2776…` (113 rows).
Line numbers refer to the final bytes.
"Base" means `34a35e2f`. "Main" means `a1e28d8b`'s `envoy.ts`, `registration-state.ts` and `role-topics.ts` swapped in.
All build swaps for the breaks ran in a separate worktree, `/legion/scratch/tmp/infra9352.r17/wswap`, with the same harness and tests (`r3fix/wswap3.sh` with `--timeout 50000`, `r3fix/wswap3n.sh` with bun's default timeout). Each run swaps in a build's three production files, runs the tests, restores them and checks them with `cmp`.
Earlier runs swapped files in wfix13157 itself while HarnessR2 read it; I stopped that and restored wfix13157.

## Changes by cause

### Cause 1: a call is for the host's session at the call's start; that session owns what the call owes, and its removal cancels only that session's debt
- The subscribe tool (`envoy.ts:6916,6931`) reads `asking = hostSessionID()` when the call starts, before it waits its turn. Its `PendingFollow` carries that value as `owner` (`:2973`).
- `owe(owner, subjects)` (`envoy.ts:3031-3036`) is the one function that owes follows.
  - The tool owes every subject it asked for that is followed once its registration is accepted (`:6952-6956`). That includes an "already" answer, per the architect's (1) on row 46.
  - The settlement owes what each pending follow added or claimed, through `acceptFollows` (`:3037-3046`, `:3054`).
  - So a move transfers nothing: the debt goes to the session that asked, never to the host at the time of the answer. That was finding 3 and row 24.
- `disown(owner, subjects)` (`envoy.ts:3047-3050`) cancels only that owner's debt.
  - The unsubscribe tool keys it to the host at the call's start (`:6986,6998`).
  - A refusal keys it to the host at the start of the registration that was refused (`:5011,5086`).
  - A pass that forgets another session cancels that session's agent subject from the pass host's debt (`:5624`), as main's one set drops it. That is row 41: C's own call owes `agent(A)`, and the pass that forgets A takes it back.
  - The plugin's bound session decides none of these (ruling (c), 1ed5831d and edc87f14).
- `dropFollow` (`:3026-3030`) no longer touches another session's debt. `unfollow` (`:3083-3089`) is main's code.

### Cause 2: a topic is role-only for a session only when that session's own record lacks it
- `leftRecords` (`envoy.ts:3284-3287`) holds, for each session the plugin left, its local subjects and its own record. The own record is the ledger topics at the time of leaving (`:1071`).
- `roleOnlyIn(id)` (`:3288-3292`) says a subject is role-only for a session when that session's record and its owed follows both lack it. A role close drops only those subjects: `closeSubjects` (`:4902`) and `dropRoleSubjects` (`:5424`).
- `role-topics.ts:124-125,150-162` (`open`):
  - `follow` gets the opening's session. It returns `undefined` when that session's set is not the plugin's.
  - In that case the opening follows nothing, and it marks role-only only what the session does not own (`owns`).
  - Subjects inherited from a closed role or from an earlier opening stay role-only only when the session does not own them.
  - `owns` is optional, so the existing constructions in `role-topics.test.ts` and `registration-state.test.ts` stay unchanged.
- A claim that lands for a session other than the plugin's adds the opening's subjects to that session's left record (`envoy.ts:4831-4838`). It never touches the current host's set. That session's next visit follows them while its opening stands (`:1082-1084`).
- A 409-self answer moves the hold to the claimant when the plugin had landed that hold for another session. It marks that hold unconfirmed, as `settleEndedHolds` does for a restored hold (`registration-state.ts:397-403`), so each later pass claims the role again just as main does, instead of reading its holder. Row 31 is the landing's row (the architect's (a), d1fa32f6), and the #190 row below is the unconfirmed mark's row.
- `role_set` answers from the listener's grant (`envoy.ts:7176-7178`, row 40).
- Item C:
  - `openingWants` (`:4840`) is the one predicate. The leave (`:1060`) and the return (`:1083`) use it.
  - Recovery gives a role-named topic that is not the session's own the fate `role` and never follows it.
  - The leave filter applies `roleTopics.names` (`:1066`) beside `isRoleBound`.
- Finding 4: `followRecordedTopics` (`:1088-1094`) follows only what the session file records. It reads no consumer-snapshot clocks.

### Cause 3: a follow stays owed until its write succeeds
- `confirmOwed` (`envoy.ts:3277-3283`) clears an owed subject only once the newest replay state in the session file holds it. It runs after the write, for the session written (`:3310`).
- Base deleted the debt before the write.
- The pass that opens a visit writes owed follows (`:5665`).

### Items D and E
- Item D, the five-kind rows (`registration-retry.test.ts:2673-2732`):
  - Each row now checks the first registration after the return.
  - The `own-*` kinds also subscribe `ROLE_TOPIC`, a topic that a role names.
  - `role-new` checks the first registration after its reclaim (`:2702-2712`).
  - Finding 5's row is `own-unrecorded` with the role-named topic. Finding 1's row is new (`:3086-3118`): the left session "never subscribed" the topic.
  - Row 46's row is new (`:3247-3272`). After a silent move to B, B subscribes a topic the plugin already follows and gets the answer "already"; B follows and registers that topic once a pass applies the move.
- Item E:
  - `ARCHITECTURE.md:25-28` now holds the invariant and one sentence: only what something other than the left session holds may cross a switch.
  - `continues` (`envoy.ts:1042-1048`) uses the pure `sessionRoleElsewhere` (`:4843`). The notice stays in `rebind`, which is byte-equal to main's.
  - `reconcileNow` has no restore step.
  - `owe` is the one function that owes follows.

## Rows and breaks

Each break is the final bytes with one fix reverted (`r3fix/builds/cB1`, `cnB2`, `cnB3`, `cScope`, `cAdded`, `cForget`, and `cur` for the unconfirmed mark). Logs are `r3fix/m-m10-*.log`.

| build | harness rows (113) | registration-retry, registration-state and role-topics (210) |
|---|---|---|
| final bytes | 113 pass | 210 pass |
| base `34a35e2f` | 104 pass; 9 fail: 22, 23, 24, 25, 26, 38, 40, 41, owed-scope | 2 fail: `own-unrecorded` (finding 5), "never subscribed" (finding 1) |
| main | 112 pass; 1 fail: owed-scope (main's one set drops C's U; the row is in "checked on this build only") | 8 fail: the eight f09d4197 rows |
| B1, cause 1 reverted (owner taken after the call waits, `dropFollow` cancels the host's debt, no `disown` anywhere) | 3 fail: 23, 24, 41 | 0 fail |
| B2, cause 2 reverted (`follow: followNew`, no `owns`, closes drop everything, no 409-self landing, no `role_set` catch, base's `unheldOpening` and clock pre-follow) | 4 fail: 22, 25, 38, 40 | 1 fail: "never subscribed" |
| B3, cause 3 reverted (debt deleted before the write) | 2 fail: 26, owed-scope | 1 fail: `own-unrecorded` |
| scope, the unsubscribe's removal keyed to the bound session | 1 fail: owed-scope | 1 fail: round 2's "a subscribe and an unsubscribe made after a move no session event announced leave the topic out of the session moved to" |
| added-only, the tool owes only the subjects it added | 1 fail: 46 | 1 fail: row 46's row |
| forget, no cancel when a pass forgets another session | 1 fail: 41 | 0 fail |
| unconfirmed, the 409-self landing leaves the hold confirmed (the previous bytes) | 0 fail | 1 fail: the #190 row |

- The owed-scope row fails under B3 because both of its owed U follows exist only through cause 3: the order drops both writes.
- B1 passes the owed-scope row because base's `dropFollow`, which cancels the host's debt when the host differs from the plugin's session, gives the same result in that order. The scope break shows that the row pins the host-keyed removal.
- Row 46's unit row passes at `34a35e2f` and on main, and fails only with the added-only break. `34a35e2f` owed the requested and followed subjects to the host after the call waited, which covers this order. Your message expected it to fail at `34a35e2f`; it does not.
- Row 47 (seed 3 #240's order) passes at the final bytes.

## Seed 2 #62 (not a regression of this change's rules) and seed 3 #190 (a regression, fixed)

**Seed 2 #62:** `start(clock,S names only V) claim(R) childRemoval(T) switch(resume,C) subscribe(T) … claim(R) unsubscribe switch(fork,B)`. I probed it at these bytes (`r3fix/p-62b.jsonl`) and traced it with temporary logs, since removed.
- What happens, in both builds:
  - A's claim of R lands after the host left, and the plugin lands that hold for A.
  - B's pass hands A's hold back (`settleRole`, `envoy.ts:5780`).
  - C's queued `role_set` claim of R then runs for B, which is now the plugin's session. The listener answers 409 naming B itself.
  - Because a tool claim is not soft, `claimRole` refuses ("role R is held by session B; the claim was refused") before any landing (`registration-state.ts:393-395`).
  - So B holds R at the listener, and neither build's plugin holds or opens R for B.
- Main's B ends with T only because main carried C's own T into the fork; head's B carries none of C's own topics (f09d4197). C's T was still owed, not written, since C's opening pass waited behind the claim.
- The harness gives B a right to T as R's holder by the listener's facts. Neither build's plugin acts on that, so main's T is a carry.
- To have B follow T, a non-soft claim answered 409-self would also have to land the hold. That widens the architect's (a) beyond the narrowed re-claim allowance, which is the architect's call, so I left it alone.
- **The extra `unsubscribe A: T`** is cause 2's consequence. When A's hold ends, T is role-only for A, because A's own record lacks T, so R's topic leaves A's row. Main kept T there only because its one set held C's T. HarnessR2 would need to allow it the way the "#172 release" allowance does.
- `34a35e2f` already showed #62 (HarnessR2's table), so this round did not introduce it.

**Seed 3 #190:** at the heartbeat, the head noted "envoy: registry heartbeat failed (listener overloaded)…", and main noted nothing. The architect ruled (2ce12c42) that the re-claim allowance does not cover it.
- **Request-level diff of the heartbeat step.**
  - Main: `register B: U V agent(B)`, `answer … = 200`, `claim B S`, `claimed B S = 409self`.
  - Head at the previous bytes: `register B: U V agent(B)`, `answer … = 200`, then a read of S's holder (`GET /v1/roles/S`) that the listener log does not list. In this order holder reads answer 503, which fails the heartbeat and makes the notice.
- **Cause:** the 409-self landing left the hold confirmed. `settleRole` (`envoy.ts:5795-5818`) then treated it as a settled hold and reasserted it through `reassertRole`'s holder read on each heartbeat. Main holds nothing there, so it claims again.
- **Fix:** the landing marks the hold unconfirmed (`registration-state.ts:400`). Later passes then take `settleRole`'s claim path and send `claim B S` like main; the 409 naming B leaves the hold as it is.
- With the fix, #190 has no unexplained or named difference (`r3fix/p-190n2.jsonl`), and its heartbeat step equals main's request for request.
- The re-claim difference HarnessR2 allowed is gone with it: the head claims again just as main does.
- **Row:** `registration-retry.test.ts:3274-3316`, "a hold that a 409 naming the claimant moved to the session the host is on is claimed again at the heartbeat, as main claims it, not read through its holder". It parks the next claim and waits for the heartbeat to send it.
  - It fails at the previous bytes (the heartbeat never claims).
  - It passes with the fix, on main and at `34a35e2f`.
- My first reading, which I reported, was wrong. Main's own reassert notes the same failure for a hold it got by grant (`r3fix/ctl190.jsonl` row 1), but that was not the question: main does not reassert in #190.

## The envoy.test.ts failure: A/B

The test is "a process the session starts gets the variables and claims nothing, since its session is another".
Each run executes only that test with `bun test extensions/envoy.test.ts -t '<name>'` under the bun lock.
The runs alternate between builds in this worktree. Each run swaps in the build's three production files, runs the test, restores the files and checks them with `cmp` (`r3fix/abn.sh`; every run restored).
The time is the test's duration as bun prints it. The test fails when the child process waits past its deadline for its "no env" grandchild's report. That deadline is half the time left in the test, about 2 s under bun's default 5 s timeout.
A passing run prints no duration.

**Default timeout (the command as named):**

| run | my bytes | `34a35e2f` | main `a1e28d8b` |
|---|---|---|---|
| 1 | fail, 2049 ms | fail, 2013 ms | fail, 3212 ms |
| 2 | fail, 2224 ms | fail, 2107 ms | fail, 2095 ms |
| 3 | fail, 2028 ms | fail, 2023 ms | fail, 2194 ms |
| 4 | fail, 2118 ms | fail, 2510 ms | fail, 2079 ms |
| 5 | fail, 2068 ms | fail, 2071 ms | fail, 2111 ms |
| 6 | fail, 3105 ms | fail, 2070 ms | fail, 2022 ms |
| 7 | fail, 3003 ms | fail, 3407 ms | fail, 2036 ms |
| 8 | fail, 2193 ms | fail, 2016 ms | fail, 2169 ms |
| 9 | fail, 2018 ms | fail, 2086 ms | fail, 2619 ms |
| 10 | fail, 2035 ms | fail, 2386 ms | fail, 2098 ms |

My bytes and `34a35e2f` alternated in one series; main ran 10 times right after.
"My bytes" there means the bytes before the removal-scope change, which touches only the unsubscribe tool and the refusal path.

**With `--timeout 50000`,** so the grandchild gets about 25 s: the single test passed 10 of 10 times at my bytes and 10 of 10 at `34a35e2f`, alternating (`r3fix/ab-ab1-*.log`). The whole file passed 3 of 3 times at each, alternating: 1263 pass, 0 fail each time (`r3fix/abw-w1-*.log`).

**Verdict:** the failure is a timing problem in this pod, and `34a35e2f` and main have it too. It is not this round's regression. The architect accepted that reading.
I raised no deadline.
My earlier report took the failure for a possible regression. That was a mix-up: the runs that passed went through the swap script, which passes `--timeout 50000`, and the runs that failed used the default timeout.

## Checks
All ran under `flock /legion/scratch/tmp/infra9352.bun.lock`, from `packages/pi-envoy` unless a line says otherwise, at the final bytes.
- `bun test extensions/registration-retry.test.ts src/registration-state.test.ts src/role-topics.test.ts`: 210 pass, 0 fail.
- `bun test --timeout 50000 extensions/role-differential.test.ts` (final8): 113 pass, 0 fail.
- `bun run typecheck`: exit 0.
- `bun test extensions/envoy.test.ts` (whole file, default timeout): 1262 pass, 6 skip, 1 fail (151 s). The one failure is the pod-timing test in the A/B above (4022 ms); it fails the same way at `34a35e2f` and at main.
- `bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/pi-envoy/`, from the worktree root: exit 0, "Checked 150 files…, No fixes applied", after `biome format` wrapped one line of `envoy.ts`.
- `bun scripts/semantic-line-breaks.ts packages/pi-envoy/ARCHITECTURE.md`, from the root: exit 0.
- The rows and the whole `envoy.test.ts` ran before that wrap. Typecheck and the three unit files (210 pass) ran again after it.

## Body lines (for the PR body)
- A call is for the host's session at the call's start. That session owns every followed topic the call asked for, "already" included. A move transfers nothing, and an unsubscribe or a refusal cancels only that session's owed follow.
- A topic is role-only for a session only when that session's own record (its ledger and its owed follows) lacks it. A role's close never drops a topic that the arriving session owns.
- A role claim that lands after its session was left settles for that session on its next visit. A 409-self answer settles the hold for the session that claimed. `role_set` answers from the listener's grant.
- A follow whose session-file write fails stays owed until a write records it.
- "a process the session starts gets the variables and claims nothing, since its session is another" fails in this pod under bun's default 5 s test timeout at this head, at `34a35e2f` and at main alike (10/10 each). Its grandchild has about 2 s to start. It passes with `--timeout 50000`. This is pod timing, not this change.

## Decisions for the architect
- **The 409-self landing** (`registration-state.ts:397-403`): accepted as (a) in d1fa32f6. A 409-self settles the hold for the session that claimed, with row 31 as its row. After 2ce12c42 on seed 3 #190, the landed hold is unconfirmed, so later passes claim it again just as main does and send no holder read that main does not. The re-claim allowance is no longer needed.
- **Owing "already" topics**: confirmed as (1). A call owes every followed topic it asked for, "already" included, to the host's session at the call's start (row 46).
- **The scope of `disown`**: ruled as (c) in 1ed5831d and edc87f14. A removal cancels only the debt of the host's session at the call's start, the same session that owns what a subscribe owes; the bound session decides neither. I dropped my both-sessions version, the bound-session version and the per-visit option.
- **No `role-topics.test.ts` row**: accepted as (c) in d1fa32f6.
- **Seed 2 #62**, for the architect: B ends holding R at the listener with no T in either build's plugin; main's T is a carry. Making B follow T would need a non-soft claim answered 409-self to land its hold too, a widening of (a). The extra `unsubscribe A: T` follows from cause 2. Neither is changed.

## Notes
- Diff stat against `a1e28d8b`: 6 files changed, 1590 insertions(+), 100 deletions(-). Against `34a35e2f`: 6 files changed, 263 insertions(+), 152 deletions(-).
- Final hashes: `envoy.ts` `13833ae4…`, `role-topics.ts` `38674e45…`, `registration-state.ts` `918e5072…`, `registration-retry.test.ts` `b0244f0f…`, `ARCHITECTURE.md` `5e9a4522…`, changelog fragment `a0d56ccd…`.
- The diff adds no comments.
