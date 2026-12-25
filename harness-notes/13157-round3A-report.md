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

## After 2a0e997b: the harness limits (bytes in `h3/final2/`)
`test/role-differential.ts` is unchanged (`1464e564…`). Only `extensions/role-differential.test.ts` changed; it is now `962ea764…`.

**Take-back pairing control (SEED_3_95, row 42's order).**
- Main's steps are copied into a this-head-like copy: T and U are dropped from B's lines and follows, and B's step-5 take-back `unsubscribe B: T` is removed.
- Paired with main's real steps: nothing is reported. This half needs the pairing; the old rule left this head's registration unmatched.
- Main's step 8 is then corrupted with two extra `register B: T U agent(B)` + answer. One is taken back against main's debt of one. The other is reported as `8 requests` and `8 carried`.

**Owned-fate control (new order `OWN_AGAIN`: `start(own) hold subscribe switch(new,B) answer(200)`).**
- The this-head-like copy drops A's U from B's lines and follows. Against main: nothing is reported. This half needs the narrowing: without it, the repeated subscribe would be voided as never sent.
- With A's start registration corrupted to `403U` in both copies, A does not own U before the repeated subscribe. Main's B carrying U is then reported as `3 follows`.

**Row 35** is now feasible: `switch(none,B) child(T) switch(resume,A) switch(resume,B) heartbeat heartbeat`, renamed "as resumes … on a return". It shows the same release at step 4 as the fork form, and its JUDGED control (step 4) is unchanged.

**The same scan found two more infeasible orders, both now resumes.** A scan of every fixed order found no other new or fork switch to a visited session.
- The FIXED order "a refusal answered while the host is on another session …": its two later `new` switches are now resumes, and both builds still give `["T","agent(A)"]` at step 6.
- `ROW_CARRIED`: `switch(new,A)` is now `switch(resume,A)`, with the same steps.

**Rows:**
- `34a35e2f`: 93 pass, 8 fail (22-26, 38, 40, 41).
- main `a1e28d8b`: 101 pass, 0 fail.
- Biome check is clean, and `tsgo --noEmit` exits 0. Logs: `h3/rows2-34a3.log`, `h3/rows2-main.log`, `h3/ctl-1.log`.

**Open, not fixed: a latent comparison gap.** Run through `compare`, the FIXED order above reports `5:carried` (in both its old and its feasible form): main's B registers A's opening T after A's `403T`, and the model expires every left opening of a refused token. The FIXED row checks only its follows pick, and no seed draws this, so no count changes. I did not widen the expiry, since that would widen an excuse.

## Harness fault found at Fix13157R2's candidate: row 34 (bytes in `h3/final3/`)
**The fault.** The candidate gave 100/101 because of row 34 (seed 3 #156), at `7:follows`.
- At step 7 the plugin is still bound to B (the host is A after two silent moves) when `claimed A R = grant` lands.
- Main follows R's T in its one shared set, so B carries it. The candidate keeps T for A's next visit.
- The comparator judged B's follows with the model as of the last moment the host was on B (step 4). At that point no grant existed, so T counted as B's.

**The fix** (`test/role-differential.ts`). The bound-session view keeps the model as of that moment, but takes the role grants and holders as they stand at the step. Under those facts, T belongs to A and is foreign to B, which is f09d4197's class. The `compare` doc comment says so.

**Control** ("the bound-session control", SEED_3_156):
- A copy of main's steps without T at step 7, against main: nothing is reported.
  - With `h3/final2/`'s module, the same half reports `7 follows`.
  - Re-judging the candidate's stored probe (`r3fix/p-v3.jsonl` row 34) with the new module gives nothing.
- The same copy against main with step 7's grants and holders emptied (A not granted R): `7 follows`.

**Rows:**
- `34a35e2f`: 94 pass, 8 fail (22-26, 38, 40, 41).
- main `a1e28d8b`: 102 pass, 0 fail.
- Biome check is clean, `tsgo` exits 0, and neither file has a line comment.

**sha256:** `test/role-differential.ts` `db7285bd5ba667a5…`; `extensions/role-differential.test.ts` `69c84408a3ed1b8b…`.

Logs: `h3/rows3-34a3.log`, `h3/rows3-main.log`.

## The disown-scope row (architect d1fa32f6), bytes in `h3/final4/`
`test/role-differential.ts` is unchanged (`db7285bd…`). `extensions/role-differential.test.ts` is now `7aa30268…`.

**The order** (`DISOWNED`), feasible:
- `start(plain) switch(new,C) drop subscribe switch(resume,A) move(C) unsubscribe heartbeat switch(resume,A) switch(resume,C)`.
- C subscribes U on its own visit while its replay-state writes are dropped, so U stays owed.
- After the return to A, a silent move to C leaves the plugin bound to A, and the unsubscribe of U is A's call.
- The heartbeat applies C's visit, and C returns once more.
- The tool events only unsubscribe U, so the order uses U where the decision says T.
- A had no owed U, so the order does not check that A's owed topic goes.

**The fixed row** (both builds): C follows `["U","agent(C)"]` at step 7 (C's visit after the move) and at step 10 (after C's return).

**Negative control** ("the disown-scope row catches C losing its owed U"): main's own steps give that value. The same steps with U dropped from C's follows from step 7 give `["agent(C)"]` at both picks, so the row fails on them.

**The row and its control alone:**

| tree | result |
|---|---|
| main `a1e28d8b` | 3 pass |
| `34a35e2f` | 3 pass |
| Fix13157R2's candidate (`envoy.ts` `7a2a043a…`, `registration-state.ts` `3b1bbd37…`, `role-topics.ts` `38674e45…`, copied into wharness, then restored and checked with `cmp`) | 3 pass |

Main passes the order: at step 6 it sends `unsubscribe A: U`, and C's U comes back at C's visit through its row. The candidate's differential probe of the order is also clean.

Logs: `h3/disown-{main,34a3,cand}.log`, `h3/probe/disown*.jsonl`.

## The disown-scope row, strengthened (bytes in `h3/final5/`)
`test/role-differential.ts` is unchanged (`db7285bd…`). `extensions/role-differential.test.ts` is now `3f2bade3…`. The final4 row did not test the scope: C's U came back from C's listener row. It is replaced.

**The order** (`DISOWNED`, feasible):
- `start(plain) switch(new,C) drop subscribe switch(resume,A) drop subscribe move(C) unsubscribe reads(unknown,known) heartbeat switch(resume,A) switch(resume,C)`.
- C's U and A's U are each written to the listener but dropped from the session's replay state, so each lives only as owed.
- A's unsubscribe is made during the silent move to C, while the plugin is still bound to A.
- From then on, interest reads fail, so C's row cannot bring U back.

**The row** ("an owed follow's scope", this build only): C follows `["U","agent(C)"]` at step 10 (C's visit) and step 13 (after C's return), and A follows `["agent(A)"]` at step 11.

**The negative control** gives that value on main's steps with U added to C's follows from step 10 on. Main's own steps give `["agent(C)"]` at both C steps, so the row catches C losing U.

**Results:**

| tree | row | control | whole rows file |
|---|---|---|---|
| main `a1e28d8b` | fail at steps 10 and 13 | pass | 103 pass, 1 fail (this row) |
| `34a35e2f` | fail at steps 10 and 13 | pass | 95 pass, 9 fail (22-26, 38, 40, 41, this row) |
| candidate (`envoy.ts` `7a2a043a…`) | fail at steps 10 and 13 | pass | not run |

- **Main fails because of its one shared `followed` set.** At step 8, A's unsubscribe sends `unsubscribe A: U` and takes U out of the shared set. At C's visit (step 10), C's row cannot be read and its replay state lacks U, so main registers `C: agent(C)` only.
- **The candidate keeps an owed U when nothing unsubscribes it.** Probe x2n is the same order without the unsubscribe: at C's visit (step 7) the candidate registers `C: U agent(C)` and C follows U.
- **The candidate loses C's owed U to A's unsubscribe.** In probe x2, A's unsubscribe at step 6 sends no request, since the candidate's A does not follow U. Still, at C's visit (step 8) the candidate registers `C: agent(C)` only, and C follows `["agent(C)"]`.
- So A's unsubscribe clears C's owed U at the candidate. That matches your reading that the candidate clears owed follows for both the plugin's session and the host's session.

Logs: `h3/disown5-{main,34a3,cand}.log`, `h3/rows5-{main,34a3}.log`, `h3/probe/disown4-{34a3,cand}.jsonl`.

## The scope row corrected by the architect (1ed5831d), bytes in `h3/final6/`
`test/role-differential.ts` is unchanged (`db7285bd…`). `extensions/role-differential.test.ts` is now `db6af1c2…`. The order and the head-only describe are the same as in final5.

**The rule:** a call belongs to the host's session at the call's start. After `move(C)`, the unsubscribe is C's call, and it cancels only C's debt.

**The row now expects:**
- C does not follow U at step 10 (its visit) or step 13 (after its return): `["agent(C)"]`.
- A follows `["U","agent(A)"]` at step 11, so A's owed U survives to A's return.

**The control** catches both wrong scopes:
- Main's steps with U added at A's step 11 give the expected values.
- Main's own steps, a scope that also clears A's owed U, give `back: ["agent(A)"]`.
- The same with U also kept for C from step 10, a scope that keeps C's owed U, give U at steps 10 and 13.

**Results:**
- main `a1e28d8b`: the row fails at step 11 only, and the control passes. At step 8 main sends `unsubscribe A: U`, which takes U out of its one shared set. With interest reads failing and A's replay state lacking U, A's return at step 11 follows `["agent(A)"]`. Steps 10 and 13 hold.
- `34a35e2f`: the same. The row fails at step 11 only, and the control passes.
- So main does not pass the corrected order.

Logs: `h3/disown6-{main,34a3}.log`.

## Round 3 (B): three trees at the candidate
**Result against the bar.** The head does not meet it. Its rows pass 104/104 on the final6 bytes, but its seeds show 11, 9 and 15 unexplained sequences.

Sorting them found harness faults, now fixed in final7, and head regressions. With final7, the head fails one row (46, a new regression) and its seeds still show 0 / 4 / 5 unexplained. Main meets its bar on both byte sets: every row except the head-only scope row, and seeds 0 / 0 / 0.

### Files used (sha256)
- **Head:** wharness at `34a35e2f`, with Fix13157R2's changed production files copied in. `git -C wfix13157 status` shows no other changed production file; the other changed files are `ARCHITECTURE.md`, a changelog fragment and `registration-retry.test.ts`.
  - `extensions/envoy.ts` `38f1c8190cdb281ac96a3f8011f91e1d37e7f93d494167f992e5481067fad095`
  - `src/registration-state.ts` `3b1bbd3709115f751ca07cc58558a890807defe26ed60bdedc841926b2b389ac`
  - `src/role-topics.ts` `38674e4533b3d9418d237a364b28d21cfc908f5a33644b5c9a3d8dad86a6c06d`
- **Base `34a35e2f`:** `envoy.ts` `ce1e4b51…`, `registration-state.ts` `7b3b998e…`, `role-topics.ts` `75bacffa…`.
- **Main `a1e28d8b`:** `envoy.ts` `3c568d32…`.
- **`test/main-build/`:** `envoy.ts` `3c568d32…`, `registration-state.ts` `c706e7c8…`, `role-topics.ts` `75bacffa…`; `test/main-build.ts` `25ebee65…`.
- **Harness for the seed run** (final6): `test/role-differential.ts` `db7285bd…`, rows `db6af1c2…`.
- **Harness after the fixes** (final7, in `h3/final7/`):
  - `test/role-differential.ts` `e37ce499c3f8567e48a055b727fa1e8e817576f4fb4a216c216f55da4b8f9758`
  - `extensions/role-differential.test.ts` `df1474cfadaf1986dd0ad95cdca5a828529e66fc55d3b285f88fe7d51560ef90`
- Wharness is back at `34a35e2f`. Its production files were checked clean with `cmp` and `git diff` after every head run.

### Three-tree run on the final6 bytes (`h3/run-r3b.sh`, logs `h3/r3b-{head,34a3,main}/`)
| tree | rows | seed 1 | seed 2 | seed 3 | wall |
|---|---|---|---|---|---|
| head (candidate) | 104 pass, 0 fail | 11 unexplained, 237 s | 9, 224 s | 15, 264 s | 761 s |
| `34a35e2f` | 95 pass, 9 fail (22-26, 38, 40, 41, scope row) | 2, 211 s | 3, 190 s | 0, 249 s | 689 s |
| main `a1e28d8b` | 103 pass, 1 fail (scope row) | 0, 194 s | 0, 210 s | 0, 250 s | 693 s |

The whole run took 2,159 s. The named outcomes were 0 in every seed.

### Harness faults found among the head's survivors, fixed in final7
Each fix comes with its control. The seed observations were re-judged with the final7 comparator: the plugin observations do not depend on the comparator, and the generator is unchanged.
1. **The tool-aba answer.** The candidate's `role_set` answers a claim that lands after the host left and came back with the listener's grant ("Now holding role: …"), per 2a0e997b. Main answers "… ran; nothing was claimed". Such a different `role_set` answer is now named as main's left-call outcome ("tool-aba"), not left unexplained.
   - Sequences: seed 1 #0, #41, #53, #63, #339; seed 2 #58, #108; seed 3 #159, #188, #387.
   - Controls: the answer changed in row 40's order is named `leftCall`. The same change for a claim whose host stayed is reported as `2 answered`.
2. **Take-backs and carried registrations judged as of their place in the log.** Main carries a late-granted role's topics into the host's registration, then takes them back. Both requests are now judged with the holders, grants and role records as of their place, as requests already were.
   - Sequences: seed 1 #16, #338, #361, #388; seed 3 #344.
   - A 409 answer no longer drops another session's grant (seed 3 #344).
   - An overlapping unsubscribe this head sent now pairs with main's instead of being taken back. This fixed a new false report at `34a35e2f` (seed 1 #388).
   - Control (seed 1 #16's order): main's take-back in place gives nothing. The same take-back moved before the grant gives `8 requests`.
3. **Late grants.** A grant that lands while the host is not on its holder's session belongs to the holder alone. A session continuing the holder (a fork, or a silent move into an unknown session) takes it on only once a claim of the role is answered on that session (2a0e997b: "settled for the session that made it … never against the current host").
   - Sequences: seed 1 #190, #246.
   - Controls: a fork that registers the late grant's topic only after its own claim (seed 1 #246's order) gives nothing. A fork missing the topic of a grant that landed before the fork gives `3 requests`, `3 follows` and `4 follows`.

### Rows on the final7 bytes (`h3/run-rows-r3b.sh 9`, logs `h3/rows9-*.log`)
| tree | rows (110) |
|---|---|
| head (candidate) | 109 pass, 1 fail: row 46 |
| `34a35e2f` | 101 pass, 9 fail: 22-26, 38, 40, 41, scope row |
| main | 109 pass, 1 fail: scope row |

### Seeds re-judged with final7 (`h3/rejudge/final9-*.jsonl`)
| tree | seed 1 | seed 2 | seed 3 |
|---|---|---|---|
| head | 0 unexplained; named #0, #41, #53, #63, #339 | #61, #62, #194, #237; named #58, #108 | #188, #190, #206, #240, #342; named #159, #188, #387 |
| `34a35e2f` | #9, #200 | #62, #79; named #177 | 0 |
| main | 0 | 0 | 0 |

### The head's remaining survivors, sorted
Minimal orders were probed at the candidate (`h3/probe/min-r3b-cand.jsonl`).
- **Regression, row 46 (seed 2 #237).** Minimal: `start(plain) subscribe move(B) subscribe heartbeat`.
  - B subscribes U while the plugin is still bound to A, which already follows U, and is answered "already".
  - When the move applies, the candidate's B follows `agent(B)` only. Main's B follows U.
  - Under 1ed5831d the call is B's, and B was told U is followed. The candidate's subscribe tool records only added subjects for the asking session (`envoy.ts:6912` `asking = hostSessionID()`, `:6933` the added/already split, `:6948` `acceptFollows(pending, [...pending.subjects, ...pending.claimed])`). An already-followed topic is owed to no one.
  - Row 46 fails at the head and passes at `34a35e2f` and on main.
- **Fewer re-claims than main; regression or intended, needs the architect (seed 2 #61, seed 3 #190, #206).** Minimal: `start(opened,B records S,S names only V) claim(S) switch(resume,B) claimed(grant) heartbeat`.
  - At the heartbeat, main sends `claim B S` and gets `409self` again. The candidate does not.
  - The candidate's `registration-state.ts` (its 5-line change) lands the hold when a claim is answered `409self` after another session's hold. After that, later passes no longer re-claim.
  - Main's re-claims are redundant, but the request log differs, and the contract allows no such difference unless the architect rules it intended. Not fixed in the harness.
- **A return whose pass waits behind an in-flight claim (seed 3 #188, #342); unexplained, reduced.** Minimal: `start(holds,B records S) claim(S) switch(new,B) switch(resume,A)` and `start(clock,B records S) switch(new,B) claim(S) switch(none,C) switch(resume,A)`.
  - While the return's pass is held behind the claim, the candidate's restarted set lacks A's own role topic T, which main's shared set still holds.
  - Both builds agree once the claim is answered.
  - I could not decide whether this window is a regression or how the comparator should judge follows mid-switch, so these stay unexplained.
- **Not reduced; unexplained with full traces** in `h3/r3b-head/s{2,3}/results.jsonl`:
  - **Seed 2 #62.** After B's `claimed B R = 409self`, the candidate registers `B: agent(B)` and unsubscribes `A: T`. B ends without T, which main's B follows. This looks like the row 38 class surviving at the candidate.
  - **Seed 2 #194.** At A's return, main follows `T`, `V`, `agent(A)` and the candidate `agent(A)`.
  - **Seed 3 #240.** A holds S through `409self`, and S names T and V. Main registers T, and the candidate registers it only after R's `409self`. Neither build follows V, so the harness's holder entitlement may be wrong here.
  - The first four minimal variants of #62 and the three of #194 were clean at the candidate.

### Rerun commands
- Three trees, final6 bytes: `/legion/scratch/tmp/infra9352.r17/h3/run-r3b.sh`. It runs the head, `34a35e2f` and main in turn, and restores wharness.
- Rows at the three trees, then the stored seeds re-judged: `/legion/scratch/tmp/infra9352.r17/h3/run-rows-r3b.sh <suffix>`.
- Probes: `h3/probe.sh <out> <orders.jsonl>`; to judge with a given module, use `h3/probe/probe-next.test.ts`.
- Not run: the package suites, Bazel and CI.

## Rulings 4c67c273 applied; bytes in `h3/final8/`
- `test/role-differential.ts`: `06c60b379fceca18b2617cc706635f1bca9989d5c04c123570c7c643237ec578`
- `extensions/role-differential.test.ts`: `df1d277630992dc0b639df07b7316b1ae62f1b8fe7433ae79ba6c298d98166b4`
- Biome check is clean, `tsgo` exits 0, and neither file has a line comment.

**(2) Main's repeated claim (architect's A, narrowed).** This head may leave out a claim of a role that main sent, with its grant or 409self answer, only under three conditions:
- this head's listener already answered that session's claim of the role with a grant or 409self;
- the head's holders at the step's end name the session for the role;
- the step's holders, follows and notices equal main's.

The repeated-claim control, on `start(opened,B records S,S names only V) claim(S) switch(resume,B) claimed(grant) heartbeat`:
- the re-claim left out, with the hold landed for B: nothing reported;
- the same with B's earlier claim answered 503: `4 requests`;
- the same with the hold landed for A: `4 requests`.

Coverage:
- It covers seed 2 #61 and seed 3 #206, as the consequence of the architect's (a).
- It does not cover seed 3 #190. In that heartbeat step the head also notes "envoy: registry heartbeat failed (listener overloaded); retrying once in 20 s, then every heartbeat", which main does not. The notices differ, so #190 stays unexplained as a possible head regression: a failure note where main re-claims.

**(3) The wait behind an in-flight claim (seed 3 #188, #342): not observable.**
- During the wait, the head sends no request: #188 steps 6-7, #342 step 6, and the minimal `m188a` step 3 and `m342a` step 4.
- Once the claim is answered, the head's requests equal main's.
- Only the plugin's local follows differ while the pass waits.
- Probes: `h3/probe/min-r3b-cand.jsonl` (`m188a`, `m342a`, candidate `envoy.ts` `38f1c819`) and the seed traces in `h3/r3b-head/s3/results.jsonl`.

**(4) Seed 2 #194: the same window class, not observable.**
- At A's return its pass waits behind a held interest read (steps 9-10). The head sends no request, and the requests match when the read is answered.
- Minimal order: `start(opened,B records S) switch(resume,B) reads(held,known) switch(resume,A)` (`w194b` in `h3/probe/w194-cand.jsonl`). This probe ran while `wfix13157`'s `envoy.ts` was `1273e132`, an intermediate candidate.
- Side finding (`w194a`, `start(opened,B records S) switch(none,B) reads(held,unknown) switch(resume,A)`):
  - Once the read is answered, the head registers `A: agent(A)`.
  - Main registers `A: T V agent(A)`, then unsubscribes `A: T V` in the same step.
  - Both end with `agent(A)` only. This is observable in the request log but not in the end state. It is not in any seed, and I left it unfixed.

**(4) Seed 3 #240: two harness faults, fixed.**
1. A holder's role subject counted as its own even when main followed none of the role's other subjects. A held role's subject now counts as the holder's own on its visit only while main follows the role's other subjects too, as a registration already required.
   - Control (holder control): a holder of S (T, V) whose copy drops T while main follows T and V gives `3 requests`, `3 follows` and `4 follows`.
2. A catch-up registration that re-registers a token already in the session's row, but new to this head's registration earlier in the step, was not recognised. It is now.
   - Row 47 is #240's order. It passes at `34a35e2f` and on main.
   - The stored candidate observation (`38f1c819`) re-judges clean.

**Results.**
- Rows on final8 (113 rows): `34a35e2f` 104 pass, 9 fail (22-26, 38, 40, 41, scope row); main 112 pass, 1 fail (scope row).
- The candidate's bytes changed under my runs. `wfix13157`'s `envoy.ts` went `38f1c819` → `1273e132` → `296440f0` → `ce1e4b51` (34a35e2f's own), so the head rows from these runs are not valid.
  - Under `296440f0`, row 46 passed and row 47 failed. That was before the catch-up fix above.
- Seeds, re-judged with final8 on the candidate `38f1c819` observations:

| tree | seed 1 | seed 2 | seed 3 |
|---|---|---|---|
| head | 0 unexplained (5 named) | #62, #194, #237 | #188, #190, #342 |
| `34a35e2f` | #9, #200 | #62, #79 | 0 |
| main | 0 | 0 | 0 |

- Of the head's survivors, #194, #188 and #342 are the window class (nothing observable), #237 is row 46 (Fix13157R2 is fixing it), #62 is left to Fix13157R2, and #190 is the failure note above.

Logs: `h3/ctl-8.log`, `h3/rows11-*.log`, `h3/rejudge/final11-*.jsonl`.

## Round 3 (C): three trees at the candidate, rulings 2eb740f2 applied (bytes in `h3/final11/`)

**Bytes.**
- Harness: `test/role-differential.ts` `fbc7b41cb9cf8d61425120a2df7899cb65b04b35633c24da5a4ca4b8ddd2a3f9`, `extensions/role-differential.test.ts` `650aed3047172434998a745792078517c0e63455288aed43bdbb1c2310006495`. Biome check is clean, `tsgo --noEmit` exits 0, and neither file has a line comment.
- Candidate (Fix13157R2's `wfix13157`, snapshotted to `h3/cand-13833ae4/` before the runs and unchanged after them): `envoy.ts` `13833ae401149680`, `registration-state.ts` `918e5072f435a702`, `role-topics.ts` `38674e4533b3d941`. These are the only production files it changes against `34a35e2f`.

**Re-claim allowance: deleted, with its control.** No sequence needs it at the candidate.
- Seed 2 #61, seed 3 #206 and seed 3 #190: the candidate now sends main's re-claim (`claim B S`, answered `409self`) in the same step as main. The re-judge without the allowance gives none of them a difference.

**Seed 2 #62: classed under the goal; the hold is main-shared and goes on part 2's list.**
- Sequence: `start(clock,S names only V) claim(R) childRemoval(T) switch(resume,C) subscribe(T) reads(known,known) reads(unknown,held) unsubscribe claim(R) unsubscribe switch(fork,B)`.
- Hold (the same in both builds): at step 11 the listener names B as R's holder (`claimed B R = 409self`, holders `R:B`), and both builds answer C's queued `role_set` with "role R is held by session B; the claim was refused". The plugin holds nothing in either build.
- The difference: the candidate registers `B: agent(B)` where main registers `B: T agent(B)`, and the candidate ends following `agent(B)` where main follows `T`, `agent(B)`. T is C's own (C's subscribe), so this is f09d4197's goal.
- The extra `unsubscribe A: T` follows from that same goal difference. Probe `v62b` is the same order without C's `subscribe(T)`, so nothing carries T. There main sends `unsubscribe A: T` too and ends without T, as the candidate does (`h3/probe/v62-cand.jsonl`). In #62, main leaves A's T in the row only because its shared `followed` still holds C's T, which it carries into B. The candidate clears `followed` at the switch (`envoy.ts:1081`) and keeps no C topic for B (`:1074-1085`). [INFERENCE] The unsubscribe then comes from closing A's role-only R subjects at the next pass (`settleRoleTopics`, `envoy.ts:5454-5480`); I did not step through it.
- Harness change, "another session's own": a T, V, U or P that another session owns by tool and this session does not, missing here where main has it, is excused only while both builds' listeners name the same role holders, both transcripts record the same roles, and this session's recorded role does not name the token. The hold outcome must therefore equal main's; only the carried token may differ.
- Row 48 is #62's order. Goal control: main's own #62 steps with T taken out of B's registration and follows give nothing. With the holders emptied they give `11 requests`, `11 follows`, and with B recording R they give the same.
- Break (allowance off): row 48 and the goal control fail, and seed 2 #62 comes back at the candidate.

**Harness fault found and fixed: the take-out order.**
- At `34a35e2f`, row 48 failed. The head sends main's `register B: T agent(B)` plus an extra `unsubscribe A: T`. The take-out loop went in log order, so it used the one surplus slot on the registration main also sent, and the extra unsubscribe stayed.
- Releasable unsubscribes are now taken out before catch-up registrations. Break (log order again): only row 48 fails at `34a35e2f`; the candidate's seeds do not change.

**Tried and withdrawn.**
- A "waiting pass" allowance excused follows in a step where both builds hold the same requests and send none. It silenced three existing negative controls (the silent-move window, the role subject dropped after a silent move, and the owned-fate control), so I removed it with its control. Seed 2 #194 and seed 3 #188 and #342 therefore stay reported and are sorted by hand below.
- A pairing rule that kept requests main sent equally out of the take-out broke six controls and added seven candidate sequences. I removed it.

**Results on `h3/final11/`.** The seeds were run once against the snapshotted candidate, `34a35e2f` and main (`h3/run-r3c.sh`, harness final8). Their observations do not depend on the comparator, so each tree's stored observations were then judged again with final11 (`h3/run-rows-r3c.sh 11-c`), which also ran the rows.

| tree | rows (114) | seed 1 | seed 2 | seed 3 |
|---|---|---|---|---|
| candidate `13833ae4` | 114 pass | 0 unexplained (5 named) | #194 (2 named) | #188, #342 (3 named) |
| `34a35e2f` | 105 pass, 9 fail (22-26, 38, 40, 41, scope row) | #9, #200 | #79 (1 named) | 0 |
| main `a1e28d8b` | 113 pass, 1 fail (scope row, checked on this build only) | 0 | 0 | 0 |

- Named at the candidate: seed 1 #0, #41, #53, #63, #339; seed 2 #58, #108; seed 3 #159, #188, #387.
- **The candidate's three remaining sequences, sorted by hand: the waiting window, not observable** (rulings 4c67c273 (3) and (4)).
  - In every flagged step, both builds hold the same request and neither sends one. Only the plugin's local follows differ:
    - seed 2 #194: steps 9-10 (interest read held);
    - seed 3 #188: steps 6-7 (claim held);
    - seed 3 #342: step 6 (claim held).
  - Once the hold ends, the requests are judged as usual and give no difference. #188 and #342 end with requests and follows equal to main's. #194 ends with the same follows; the candidate's `register C: agent(C)` against main's `register C: T V agent(C)` before both send `unsubscribe C: T V` is judged and explained (C carries none of A's or B's).
- Against the bar: main passes every row except the scope row (checked on this build only), with seeds 0/0/0. At the candidate every row passes, and the seeds show 0 sequences unexplained apart from the three not-observable sequences above.

**Times.**
- Seeds: candidate 230 / 231 / 244 s (752 s wall), `34a35e2f` 186 / 202 / 261 s (686 s wall), main 186 / 216 / 266 s (708 s wall).
- Rows on final11: 36.4 s (`34a35e2f`), 37.5 s (candidate), 39.2 s (main). The runner with its re-judge took 192 s.

**Rerun.**
- `h3/run-r3c.sh`: seeds 1-3 at the three trees. It swaps `h3/cand-13833ae4/` into `wharness` for the candidate and restores the files.
- `h3/run-rows-r3c.sh <suffix>`: rows at the three trees, then the re-judge of the stored observations.
- `h3/probe.sh <out> <orders.jsonl>`: probe orders at the `wharness` tree.

Logs: `h3/run-r3c.out`, `h3/rows11-c-*.log`, `h3/rejudge/final11-c-*.jsonl`, `h3/brk-goal.log`, `h3/brk-order.log`, `h3/probe/v62-cand.jsonl`, `h3/probe/r48-34a3.jsonl`.

**Stop state.** `wharness` is detached at `34a35e2f`, with its production files clean and the harness files untracked (final11 bytes). Nothing is running and nothing is committed. Not run: the package suites, Bazel and CI.
