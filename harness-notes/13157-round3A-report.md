# #13157 round 3 (A): the harness reaches the change (decision 778d67ea part A)

## Where it is
- Worktree `/legion/scratch/tmp/infra9352.r17/wharness`, detached at `34a35e2f` (rebuilt after the pod replacement from `origin/sdiff` `5caacd2a`). The harness files are untracked in `packages/pi-envoy/`, and nothing is committed.
  - `test/role-differential.ts`, sha256 `1464e564f9fdac21…`.
  - `extensions/role-differential.test.ts`, sha256 `3a8c4d7c3d234883…`.
  - Frozen copies are in `h3/final/`.
- `test/main-build.ts` (`25ebee65…`), `test/main-build/` (main `a1e28d8b`'s three files: `3c568d32…`, `c706e7c8…`, `75bacffa…`) and the ten part files (`part-1` `535d8f87…`) are as recorded before. Each was checked by sha256 after the rebuild.
- Only doc comments changed, on the exported names and the internal `model`. A grep finds no line comment in either file. Biome check is clean on both files, and `tsgo --noEmit` in `packages/pi-envoy` exits 0.
- Every log is under `/legion/scratch/tmp/infra9352.r17/h3/`.

## The generator
- **Shape:** up to ten events per sequence (it was six). The host moves between three sessions:
  - A, the start;
  - B, whose transcript may record S;
  - C, which records nothing.
- **Named targets:** a switch names its target, as in `switch(new,C)`. A switch with no target keeps the old A↔B meaning, so the earlier rows read as before.
- **Feasible switches:** a new or fork switch drawn to a session the host was already on becomes a resume. Pi gives a new or forked session an id it never had. The PRNG stream is unchanged, so only infeasible sequences change.
- **Silent moves:**
  - `move(X)` changes the host with no session event and runs nothing. The plugin stays bound to the left session until a pass applies the move.
  - `switch(none,X)` moves the host and runs a heartbeat at once.
- **503s and refusals before switches:**
  - `hold` holds a reconnect's registration.
  - `park` holds the next registration, whatever sends it.
  - Each hold and park draws its answer at a later position, so an answer lands before or after the switches that follow it. A 503 has weight 3 of 12.
  - `drop` loses the session's replay-state writes until the host moves.
  - `read(known|unknown)` answers the oldest held interest read.

## The comparator, each change with its control
Each control is a row of "the comparison judges…", run on main's own steps with one side corrupted. All controls pass at every tree.

**The five excuses that were removed:**

| removed excuse | rule now | control (result expected and seen) |
|---|---|---|
| an owned token on an unsubscribe | A head-only token in an unsubscribe is excused only when the session does not own it and another session does. | seed 1 #183 with A's own U added to the head's `unsubscribe A: T V`: `3 requests` |
| the carried-answer exception (stripped duplicates, dropped `session`) | One occurrence is moved per carried token. The whole answer is compared: `tool`, `call`, `session`, `details` and `error`. | U added twice: `2 answered`. The answer labelled as another session's call: `2 answered`. A warning main did not give: `2 answered`. The single allowed move: nothing. |
| a whole notice line naming a restored token | A notice is excused only as a refusal of a carried-apart token that the build's listener refused in that step. | refusal notice of a restored U with no refusal in its step: `3 notices`. A refusal notice where both builds carry U: `2 notices`. |
| an extra `nak` | A frame is excused only as exactly `shown, received` against `not shown, received,done`. | an extra nak: `2 frame`. The exact pair: nothing. |
| the 403 label logged before the token check | The stand-in logs the answer it returned. | `hold`, `answer(403T)`: the log holds `answer A: agent(A) = 200` |

**Earlier controls, still in force:**
- reversed send: `1 requests`;
- one send missing: `4 requests`;
- `details` differing under equal text: `1 answered`;
- B carrying A's U where main's B does not: `1 requests`, `1 follows`;
- a reconnect registration missing: `1 requests`;
- a request still held at the end: `4 held`, `4 settled`.

**Named outcomes now fail.** A difference on a token that main left undecided (a 503, lost, never-sent or left-call token) is still named with its outcome. A row now fails on it the same way as on an unexplained difference.

**The plugin's session is observed.**
- Each step records `bound`, the session `envoy_whoami` reports.
- Follows are judged as that session, and both builds must be bound alike.
- A tool call's fate follows the session the plugin was bound to at the call.
- Controls: the head already bound to the moved-to session (seed 3 #393): `4 follows`. B's own role subject V dropped in the window after a silent move (seed 3 #136): `4 follows`.

**Allowances, narrowed, each with its control:**
- **This head catching up.** A registration main did not need, whose new tokens other than the agent subject are the session's own now and which main carried as foreign earlier in the visit. Its answer and inbound-restored notices count with it.
  - A catch-up registration carrying a U main never held: `6 requests`.
  - Inbound-restored notices with no catch-up registration: `6 noted`, `6 notices`.
- **A release.** An unsubscribe of tokens the session does not own, which main carried as foreign in the visit or which only another session owns by tool.
  - A release of a token main never carried: `4 requests`.
  - A release of T that only another session subscribed: nothing. The same with C's own T: `11 requests`.
- **Main's earlier carry.** A foreign token main registered for the session earlier in the visit.
  - Main's B restoring A's U from the row main carried it into: nothing. The same with B's own V also missing: `8 requests`, `8 follows`, `8 carried`.
- **Main taking a foreign token back.** Main's unsubscribe or refusal of foreign tokens, and main's next registration of that session.
  - Changed this round: each registration of the session that this head sent in the step with the same tokens apart from foreign ones, and that is not a retry of a 503 or lost answer, pairs with one such registration of main's, in order. Only main's surplus is taken back.
  - Faults it fixes: seed 3 #95 (row 42: main's one registration beside this head's one), seed 2 #135 (row 44: main's two beside this head's one) and seed 3 #139 (row 45: this head's only registration is a retry, so main's is taken back).
  - This rule narrows an excuse, so no negative control was added for it. Rows 42, 44 and 45 show where the take-back is still needed.
- **Role closing (`roleClosed`, new this round).** A held role's subject that main takes out of another session's row stops being the holder's own. It becomes the holder's own again when the holder claims the role, is granted it, or comes back while holder reads are answered. It applies to both the held-role and the recorded-role entitlement branches.
  - The head missing at R's holder the T that main closed at B and B's tool carried back (seed 2 #313): nothing.
  - The same return while holder reads are answered: `3 requests`, `3 follows`, `3 carried`, `4 follows`, `4 carried`.
- **Entitlement first (new this round).** A request is judged with the role holders, grants and transcript role records as of its place in the log. A token the session is entitled to there is never excused by an earlier moment's foreignness.
  - The roleClosed negative above fails without this, which is how the fault was found.
  - Row 30 needed the role records taken as of the request's place.
- **A repeated subscribe of an owned token (new this round)** leaves its fate `own`. The fault was seed 2 #11; it is now row 43.

## Rows 22-45 at the three trees
All three runs used the same frozen bytes. Each row of "this build's role half against main's" fails on any unexplained or named difference.

| row | `34a35e2f` | main `a1e28d8b` | `9fa77274` |
|---|---|---|---|
| 22, a return whose row read is held, to a session that subscribed T, after the other session's hold of a role naming T it never subscribed ends | fail | pass | fail |
| 23, a subscribe and an unsubscribe of U, both accepted while the session's opening row read is held | fail | pass | pass |
| 24, two subscribes of U from B, the first held, around silent moves to A and back, then an unsubscribe in B and a switch to A | fail | pass | pass |
| 25, a return to a session whose own subscribe of T met a 503, after the other session's accepted T, claim of R and removal of T | fail | pass | pass |
| 26, a return to a session whose accepted subscribe of T lost its replay-state write | fail | pass | fail |
| 27, a reconnect while a return's row read is held, to a session whose own subscribe of U met a 503 | pass | pass | fail |
| 28, a subscribe of U after a silent move back to A, then a switch to C before A's pass and a return to A | pass | pass | fail |
| 29, the left session's failed row read answered while a return to a session with a 503'd U waits on its own | pass | pass | fail |
| 30-36, seed 3's seven (#22, #30, #136, #144, #156, #172, #393) | pass | pass | pass |
| 37, seed 2's #313: a return to R's holder after B's own T, with holder reads failing | pass | pass | pass |
| 38, seed 2's #79: the session's own T after its claim of R, naming T, lands once the host left | **fail** | pass | fail |
| 39 | deleted: it needed a fork to a session the host had already been on, which Pi cannot produce | | |
| 40, seed 2's #177: the role_set answer of a claim of R that lands after the host left and came back | **fail** | pass | fail |
| 41, seed 1's #200: a subscribe of another session's agent subject while the plugin is still on that session after a silent move | **fail** | pass | pass |
| 42, seed 3's #95 | pass | pass | pass |
| 43, seed 2's #11 | pass | pass | pass |
| 44, seed 2's #135 | pass | pass | pass |
| 45, seed 3's #139 | pass | pass | pass |

**Whole file:**
- `34a35e2f`: 91 pass, 8 fail (rows 22-26, 38, 40, 41).
- main: 99 pass, 0 fail.
- `9fa77274`: 88 pass, 11 fail (rows 18-22, 26-29, 38, 40).

Every comparison control passes at all three trees.

## Seeds: counts and run times
Each seed has 400 sequences. The events are 2,033 for seed 1, 2,080 for seed 2 and 2,128 for seed 3. Each cell gives the unexplained sequences, then the bun time over ten parts. The named count is 0 in every cell.

| tree | rows | seed 1 | seed 2 | seed 3 | total wall |
|---|---|---|---|---|---|
| `34a35e2f` | 33 s | 2 (#9, #200), 174 s | 3 (#62, #79, #177), 196 s | 0, 239 s | 642 s |
| main `a1e28d8b` (main against main) | 32 s | 0, 166 s | 0, 160 s | 0, 209 s | 567 s |
| `9fa77274` | 31 s | 1 (#9), 182 s | 3 (#62, #79, #177), 244 s | 0, 294 s | 751 s |

The full three-way run took 1,976 s of wall time. Answers refused as events (an answer event with nothing held to answer): 51, 56 and 61 for seeds 1, 2 and 3, the same at every tree.

## Every survivor, sorted
Survivors from the earlier runs (this round's first three-way run, and the stopped run before the pod replacement) are included. Each probe log is in `h3/probe/`.

**Regressions of the head.** Each has a fixed row that fails at `34a35e2f` and passes on main.

1. **Finding 5: an accepted follow whose replay-state write fails.** Seed 1 #9 reduces to `start(plain) drop subscribe(T) switch(new,B) switch(resume,A)`, which is row 26. At `34a35e2f` the return registers A without T and unsubscribes T; main keeps T. The same at `9fa77274`.
2. **New: a claim that lands after the host left.**
   - **#79** (row 38). Minimal order: `start(plain) subscribe(T) claim(R) switch(new,B)`. A's tool claim of R lands as a grant while the host is on B.
     - `landHold` → `roleTopics.open(R, A)` follows T against B's restarted `followed` set. The switch emptied that set, so A's own tool T comes back "added" and is marked role-only, with the opening owed (`envoy.ts:7164` → `registration-state.ts:203-209` → `role-topics.ts:149-152`).
     - The next pass hands the hold back. `endRole` closes the role-only subjects and sends `unsubscribe A: T`, which takes A's own T out of A's row (`registration-state.ts:212-219`).
     - Main still follows T, carried from A, so the open adds nothing and main unsubscribes only `notifications.role.R`.
   - **Seed 2 #62** is the same path on a longer order. Its drained step has the same head-only `unsubscribe A: T`. There, B holds R and has just registered T, yet the head's follows also lose T; main keeps it.
   - **#177** (row 40). Minimal order: `start(opened) switch(resume,B) claim(R) switch(resume,A) switch(resume,B)`.
     - B's claim of R lands as a grant with the host back on B. Both listener logs are the same: the grant, then `register B: T agent(B)`.
     - The head's `role_set` answers `the session moved from B to B while its claim of role R ran; nothing was claimed`. Main answers `Now holding role: R / Following while it holds the role: T`.
     - Path: the same open marks the role owed because B's restarted set lacks T (`role-topics.ts:149-152`). Then `registerRoleTopics` → `registerAgain(handle, …)` (`envoy.ts:7165` → `5736-5746`) runs `handle.check` on the run's handle, whose visit ended at the switches. The role move is refused, and `sessionLeftDuringClaim` gives the "nothing was claimed" answer (`envoy.ts:7149-7175`, `4791-4799`).
     - Main follows T carried, so `owed()` stays false and the run completes.
     - [INFERENCE] I took the refusal coming from `handle.check` on the ended visit from the code. I did not trace it into the lane.
   - Seed 1 #3 had looked like this class. Its difference needed an infeasible fork and vanished once the generator was fixed (below).
3. **New in `34a35e2f`: a tool subscribe during a silent move is owed to the host session.** Seed 1 #200 reduces to `start(plain) move(C) subscribe(O) heartbeat`, which is row 41. It passes at `9fa77274`.
   - The host is C, but the plugin is still bound to A. The tool subscribes `agent(A)`, A's own agent subject, so the answer is "already", and the registration goes out for A.
   - The subscribe tool takes `host = hostSessionID()` (C) as the owner and, since `host !== sessionID`, calls `oweUnwritten(C, requested.filter(followed.has))` (`envoy.ts:6915`, `6942-6947`).
   - When the heartbeat applies the move, `restartFollows` adds `owedFollows.get(C)` (`envoy.ts:1088`). C then follows `agent(A)`, so C would receive messages addressed to A. Main's C follows only `agent(C)`.
   - The agent subject is local, so it appears in follows, not in the listener log.

**Harness faults, fixed, each rerun clean at `34a35e2f`:**
- **Seed 1 #3, seed 2 #42, #177's long form, seed 3 #95's long form: infeasible switches.** The generator drew new and fork switches to sessions the host had already been on. They are now resumes.
  - #3 is clean as a resume at `34a35e2f` (`h3/probe/s1.jsonl`). Before the pod replacement, its feasible variants (a fork to a fresh C, and resumes) were also clean, but those logs went with the pod.
  - #42 (`switch(new,A)`) still differed as a resume, until the role-closing fix below.
  - #95 (`switch(new,A)`) still differed as a resume, until the take-back pairing fix below.
  - #177 still differs as a resume, and is regression 2 above.
- **Seed 2 #11: a repeated subscribe of an owned U** turned A's fate into a pending subscribe, which the switch then voided. Fixed in the model; row 43.
- **Seed 2 #313 (row 37) and #42: role closing.** Main closed R's opening at B ("unsubscribe B: T"), and with holder reads failing it never reopened it for A. Main's T at A's return was only B's tool T, carried. The harness still counted A as entitled through the held-role and recorded-role branches. Fixed by `roleClosed`, with its two controls.
- **Seed 3 #95, seed 2 #135, seed 3 #139: take-back pairing.** Fixed as described above; rows 42, 44 and 45.
- **Row 30 under entitlement first:** the transcript role records were taken from the end of the step, not from the request's place. Fixed.

**Unexplained and not reduced:** none.

## Rerun commands
1. Setup:
   ```
   git -C /legion/scratch/tmp/infra9352.r17/repo worktree add --detach /legion/scratch/tmp/infra9352.r17/wharness 34a35e2fdb3bed725695314e8a895c45922519b8
   ```
   Then copy the harness files into `packages/pi-envoy/` untracked, and run `bun install --frozen-lockfile` under `flock /legion/scratch/tmp/infra9352.bun.lock`.
2. Rows and seeds 1-3 at all three trees, with logs in `h3/r3-{34a3,main,9fa7}<suffix>/`:
   ```
   /legion/scratch/tmp/infra9352.r17/h3/run-three.sh <suffix>
   ```
   It runs `h3/run-all3.sh` per tree, which runs `h3/run-seed.sh` per seed. Every bun test runs under the lock. The script leaves wharness at `34a35e2f`.
3. Rows only, from `wharness/packages/pi-envoy`:
   ```
   flock /legion/scratch/tmp/infra9352.bun.lock bun test --timeout 50000 extensions/role-differential.test.ts
   ```
4. One seed:
   ```
   h3/run-seed.sh /legion/scratch/tmp/infra9352.r17/wharness <seed> <outdir>
   ```
   To summarize it: `bun h3/summarize.ts <outdir>/results.jsonl`.
5. Probes:
   ```
   h3/probe.sh <out.jsonl> <orders.jsonl>
   h3/probe.sh <out.jsonl> "" <seed> <i,j>
   ```
   To view one: `bun h3/view.ts <out.jsonl> <index>`.

## Not done, and limits
- Not run: the package's whole suites, Bazel and CI.
- Three narrowings have no negative control of their own: the take-back pairing, the owned-fate rule and the generator change. Each removes an excuse or an infeasible input, and rows 42-45 hold each case.
- Row 35 (seed 3's #172, from the old two-host generator) also uses a fork back to a session already visited. It passes at every tree, and I left it as it is.
