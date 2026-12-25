
## Round 3 (A): reaching the change

Decision 778d67ea part (A), on the joint message at `34a35e2f`. Changed, untracked in `/legion/scratch/tmp/infra9352.r17/wharness/packages/pi-envoy/`, nothing committed: `test/role-differential.ts` (sha256 `RD_SHA…`) and `extensions/role-differential.test.ts` (`RT_SHA…`); copies in `h2.eWwE/final3/`. `test/main-build.ts`, `test/main-build/` (still `a1e28d8b`'s three files) and the ten part files are unchanged. `wharness` is detached at `34a35e2f` (the pushed head; its tree is `c3f134a9`'s, `envoy.ts` `ce1e4b51…`). No comment was added; doc comments of the exported `Session`, `ToolTopic`, `Event`, `Step`, `NamedOutcome`, `Verdict`, `OUTCOMES`, `generate`, `compare` and `describeSeedPart` changed.

### The generator
- Up to ten events (was six), the host moving between **three sessions**: A (the start), B (whose transcript may record S) and C (which records nothing). A switch names its target (`switch(new,C)`); one without a target keeps the old A↔B meaning, so the earlier rows read as before.
- **Silent moves:** `move(X)` changes the host with no session event and runs nothing, so the plugin stays bound to the left session until a pass applies the move (a heartbeat, a tool call's registration, a read's answer). `switch(none,X)` still moves and runs a heartbeat at once.
- **503s and refusals before switches:** besides `hold` (a reconnect whose registration is held), `park` holds the next registration whatever sends it (a tool subscribe's, a pass's); each hold and park draws its answer at a later position, 503 now weighted 3 of 12, so answers land before or after the switches that follow. `drop` loses every replay-state write of the host's session until the host moves (the `own-unrecorded` fixture as an event). `read(known|unknown)` answers only the oldest held interest read.
- Per seed (400 sequences): seed 1 SEQ1 events, seed 2 SEQ2, seed 3 SEQ3.

### The comparator
**The five excuses removed, each with its negative control** (rows of "the comparison judges…", each corrupting main's own observation):

| excuse | now | control (expected and seen) |
|---|---|---|
| an owned token on an unsubscribe | restoration counts only for follows and registrations; a head-only token in an unsubscribe is excused only when the session does not own it and another session does | seed 1 #183's old order with A's own U added to the head's `unsubscribe A: T V`: `3 requests` |
| the carried-answer exception (stripped duplicates, dropped `session`) | one occurrence moved per token, counted, and the whole answer compared, `tool`, `call`, `session` and `error` included | U added twice: `2 answered`; the moved answer re-labelled as another session's call: `2 answered`; the allowed single move: nothing |
| a whole notice line naming a restored token | a notice or UI line is excused only as a refusal of a token carried apart that the build's listener refused in that step | a refusal notice of a restored, carried-apart U with no refusal in the step: `3 notices`; the earlier #349 row (both carry U): `2 notices` |
| an extra `nak` | a frame is excused only as exactly `shown, received` against `not shown, received,done` | `not shown, received,nak,done`: `2 frame`; the exact pair: nothing |
| the 403 label logged before the token check | the stand-in logs the answer it returned: a 403 label naming no token of the registration is a `200` | `start(plain)` `hold` `answer(403T)`: the log holds `answer A: agent(A) = 200` |

**Named differences now fail.** 10ff63a2 item 1 keeps main's 503 outcome, so a difference on a 503'd (lost, never-sent, left-call) token is the head missing main's outcome: it is still named with its outcome, but every seed row and fixed row now fails on `named` as on `unexplained`. The never-sent row still checks the naming.

**The plugin's session is observed.** Each step records `bound`, `envoy_whoami`'s session (the plugin's `sessionID`), and follows are judged as that session (with the model as it stood when the host was last on it); both builds must be bound alike. Inferring it from the follows was wrong: the plugin keeps every known session's agent subject.

### Seed 3's seven (the old generator's), sorted
None is a regression; each was the harness judging main's earlier carry or a silent-move window wrongly. Each is now a row (30-36) passing at `34a35e2f`, `9fa77274` and main, and each allowance has its own negative control:
- **#136, #156, #393: the window after a silent move.** Both builds were still bound to the left session (main carrying the other session's T or U), the harness judged them as the host. Now judged as the bound session. Controls: a build bound to the moved-to session while main is not (#393 with `agent(A)` in the head's follows): `4 follows`; B's own role subject V dropped in the window (#136): `4 follows`.
- **#22, #30, #144: this head catching up.** At B's grant (or 409-self) of R the head registers `B: T agent(B)`, which main did not need since its B already held A's T. Allowance: a registration main did not need (main's row or carry held every token), whose new tokens are the session's own now and main carried as foreign earlier in the visit, with its answer and, when accepted, that step's inbound-restored notices (#30). Controls: the catch-up registration with a U main never held (#144): `6 requests`; the inbound-restored notices with no catch-up registration (#30): `6 noted`, `6 notices`.
- **#172: a release.** The head takes B's former child T out of B's row on the fork back; main does not, since its B carried A's T. Allowance: an unsubscribe of tokens main carried as foreign in the visit and the session does not own. Control: an extra release of U, which main never carried: `4 requests`.

### The findings as fixed rows
Rows 22-29 of "this build's role half against main's", each failing on any unexplained or named difference:

TABLE

### The new seeds: harness faults found and fixed
NEWFAULTS

### Seeds and main against main
RESULTS

### Rerun
RERUN

## State at stop

**Frozen bytes run three ways** (`final3/`: `test/role-differential.ts` `1c788174…`, rows file `9149b8b3…`; logs `h2.eWwE/r3f-{34a3,main,9fa7}/`):

| tree | rows | seed 1 | seed 2 | seed 3 | wall |
|---|---|---|---|---|---|
| `34a35e2f` | 84 pass, 5 fail (22-26) | 3 (#3 #9 #200), 177 s | 6 (#11 #42 #62 #79 #177 #313), 194 s | 1 (#95), 247 s | 649 s |
| main `a1e28d8b` | 89 pass, 0 fail | 0, 176 s | 0, 193 s | 0, 231 s | 626 s |
| `9fa77274` | 80 pass, 9 fail (18-22, 26-29) | 2 (#3 #9), 203 s | 6 (same as 34a35e2f), 264 s | 1 (#95), 266 s | 761 s |

Named outcomes were 0 everywhere.

**Changed after that run, and NOT yet run three ways.** In wharness, the harness files differ from `final3/`. A scratch copy is in `h2.eWwE/next/`. Biome formatted the files, and tsgo exits 0.
- Generator: a new or fork switch drawn to a session the host was already on becomes a resume. Pi never gives a new or forked session an id it already had. Only the infeasible sequences change.
- Model: a repeated subscribe of a token the session owns leaves the fate `own` (seed 2 #11).
- Model: `roleClosed`. A held role's subject that main takes out of another session's row stops being the holder's own. It becomes the holder's own again when the holder claims the role, is granted it, or comes back while holder reads are answered. Only the `heldHere` branch uses it.
- Rows file: rows 37 (seed 2 #313, positive), 38 (seed 2 #79) and 39 (seed 1 #3), plus two JUDGED controls for `roleClosed`. Neither the new rows nor the controls have been run.

**Survivors, probed with these bytes at `34a35e2f`** (`probe/m4*.jsonl`):
- **Harness faults, fixed:**
  - seed 1 #3: the difference needed a fork to a known session. Every feasible variant is clean (`3f1`-`3f4`). **Row 39 is infeasible, so delete it.**
  - seed 2 #11: fixed by the fate fix.
- **Regression, the same as finding 5 (row 26):** seed 1 #9, reduced to `start(plain) drop subscribe(T) switch(new,B) switch(resume,A)` (`9c`).
- **Regression, new: a claim that lands after the host left.** Seed 2 #79 reduces to `start(plain) subscribe(T) claim(R) switch(new,B)`, which is row 38. Seed 2 #62 is the same class.
  - Code path: the tool claim (`envoy.ts:7164`) lands for A while `followed` is B's emptied set. `roleTopics.open` (`role-topics.ts:149-152`) then marks A's own tool T role-only. When the hold is handed back, `endRole` (`registration-state.ts:212-219`) sends `unsubscribe A: T`. Main keeps T followed, so it does not.
- **Not yet sorted:**
  - seed 2 #313: still differs. The `recorded` entitlement branch (`role-differential.ts:747-755`) also needs the `roleClosed` check. Not yet edited.
  - seed 2 #42: `6:follows,carried` after the fork to resume change.
  - seed 2 #177: `10:answered`, the role_set answer.
  - seed 3 #95: `8:requests`.
  - seed 1 #200: reduces to `start(plain) subscribe(T) move(C) subscribe(O) heartbeat` (`200d`), `4:follows`, `5:follows`.

**What remains:**
1. Add the `roleClosed` check to the `recorded` branch.
2. Sort #42, #177, #95 and #200.
3. Delete row 39, and run rows 37-38 and the two new controls.
4. Rerun rows and seeds 1-3 three ways with `h2.eWwE/run-three.sh <suffix>`.
5. Append the round 3 (A) section to `13157-harness-report-final.md`.
