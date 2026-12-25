# #13157 seeded observations: causal classification and unrun probes

## Decision

The four completed seed files contain eight unexplained rows (18 field differences) and eleven rows with the same named role-tool-answer outcome.
None of the eight rows, by itself, proves a head-only missed frame.
That is not a pass: four rows stop observing A during a pending recovery/role-queue window, one row still has an unresolved entitlement classification, and seed 5 #77 retains the required main-shared part-2 loss.
The current comparator still reports all eight rows; no exception was added or widened.

The proposed cancellation explanation for seed 5 #5, #117 and #261 is not supported by their calls:

- #5 unsubscribes **U**, not the T/V subjects in the differing requests. B has no observed U subscription, and both builds answer `removed: []`.
- #117 contains **no unsubscribe or replay-removal event**. Its differing registration predates a later subscribe(T).
- #261 unsubscribes B's U, but only A owns U. Main first carries A's U into B; head does not. This is removal of foreign carry, not cancellation of B's own pending/owed U.

Five scratch probe rows were appended to `packages/pi-envoy/extensions/role-differential.test.ts`.
They preserve the implicated prefixes, drive a T frame at the previously unobserved point, explicitly release held work, and drive a second, distinct T frame before the final drain.
The parent must run them; this worker ran no tests, builds, typechecks, lint or formatter.

## Inputs and evidence boundaries

Workspace: `/legion/scratch/tmp/infra9352.r17/wfix13157`.
Observed `git rev-parse HEAD` output:

```text
9cd6f8f06364497ef25323cb25ed0ec41d9713fd
```

Observed comparator SHA-256 output:

```text
04f89f468fd36bb3222ff0e20c577991a327819ae476371eef39bbdaed6d442c  /legion/scratch/tmp/infra9352.r17/wfix13157/packages/pi-envoy/test/role-differential.ts
```

The brief identifies frozen main as `a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7` and the product commit as not pushed.
No push or remote-head check was performed here.
`test/main-build.ts:materializeMainBuild` copies the frozen role-half files and links the other modules to the current checkout; these are the harness's two builds, not two independent full deployments.

Governing decisions read:

- `joint-return.md`, including its #13157 qualifications and part-2 requirements.
- `13157-stage2.md`.
- Architect decision `dispatch://INFRA-9352/comment/2a0e997b-f966-455a-bc84-86affc20d416` and its ownership correction `edc87f14-e471-4c9f-95f9-e19f9d38da9a`.
- Grouped repair decision `dispatch://INFRA-9352/comment/06b258b8-7beb-48f8-a2e6-a9bb03eabb93`: cancellation has creation's owner; openings do not change another session's ownership; recovery remains owed until recorded; no new comparator allowance; #77 and 503-before-switch remain part 2.

Raw inputs are `/legion/scratch/tmp/infra9352-joint.CBBnv5/seed-final-{1,2,3,5}/{summary.txt,results.jsonl}`.
All per-row observations below come from the JSONL, not merely its summary.
`H` means head and `M` means frozen-main harness build.
A trace coordinate `head[9].listener[3]` is zero-based; step 0 is `start`, and the final step is `drained`.
`follows` is `envoy_whoami`'s live view; it is not proof that a topic is in that session's replay ledger or listener row.
`holders`, actual `granted`, and transcript `recorded` are different facts.
A `409self` supplies a holder fact, not a grant.

Harness facts needed to interpret the traces (`test/role-differential.ts:observe`):

- `claim(R/S)` always parks that tool claim. `claimed(...)` releases the oldest parked claim, or changes the default answer when none is parked.
- `reads(...)` changes future read modes and releases existing reads of each non-held kind. `read(...)` releases only the oldest interest read; it does not change the future mode.
- `move(...)` changes the host without running a pass. `switch(none,...)` changes the host and runs a heartbeat.
- `unsubscribe` always invokes `envoy_unsubscribe` with **explicit topics [U]** (`observe`, lines 2327–2329). These rows do not exercise omitted-topic unsubscribe.
- `child(W)` registers a child topic, not a parent own follow. A child cleared on a switch is not a surviving C entitlement.
- A frame event pushes one actual relay frame only when that host's relay is active. The harness does not infer a frame from `follows` or an HTTP registration.
- Final drain releases parked claims with `grant`, registrations with `200`, and reads with `known`, for at most `DRAIN_ROUNDS=20`; it then snapshots once. It does not implicitly revisit an earlier session, run an extra heartbeat, or redeliver a prior skipped frame.
- Every reached final snapshot in these eight raw rows has no held requests and `settled: true`. That flag means the harness's parked array is empty, not that a previously left session's obligations were verified.

## Counts checked from source rows

The completed raw count command was:

```sh
jq -s 'group_by(.seed) | map({seed:.[0].seed, rows:length, unexplained_rows:map(select(.unexplained|length>0))|length, named_only_rows:map(select((.unexplained|length)==0 and (.named|length)>0))|length, with_named_rows:map(select(.named|length>0))|length, refused_events:map(.refused|length)|add})' /legion/scratch/tmp/infra9352-joint.CBBnv5/seed-final-{1,2,3,5}/results.jsonl
```

Its output, condensed without changing values:

| Seed | Rows | Unexplained rows | Named-only rows | Rows with named | Refused answer events |
| --- | ---: | ---: | ---: | ---: | ---: |
| 1 | 400 | 0 | 5 | 5 | 51 |
| 2 | 400 | 1 | 2 | 2 | 56 |
| 3 | 400 | 2 | 2 | 3 | 61 |
| 5 | 400 | 5 | 1 | 1 | 59 |

The eight unexplained rows contain 3 request-field entries, 8 follows-field entries and 7 carried-field entries, totaling 18.
The eleven named entries all have field `answered` and outcome `the answer to a tool call the host left (tool-aba, tool-switch-403)`.
There are ten named-only rows because seed 3 #188 has both named and unexplained entries.
The seeded assertion still requires both `unexplained: []` and `named: []`; these outputs cannot be called a passing seeded suite.

## Per-row classification

### Seed 2 #194 — pending interest-read return window; no driven frame in the difference

Exact sequence:

```text
start(opened,B records S) read(known) frame(T,before) frame(T,between) switch(none,B) reads(held,unknown) move(C) claimed(409) move(B) switch(resume,A) switch(none,C)
```

Observed:

- Both start with `register A: T agent(A)` accepted, then `claimed A R = 409self`. A records R; B records S. There is no actual grant.
- Step 4 registers B with T/V and answers B's S claim `409self`. This supplies the T/V live set that M later carries.
- Steps 6–8 make silent host moves; `claimed(409)` at 7 answers no parked claim, so it does not revoke R:A or S:B. No claim HTTP line is logged there.
- At step 9 H and M are bound/active A/A and both hold `interest`. H follows `[agent(A)]`; M follows `[T,V,agent(A)]`. The comparator reports follows and carried (carried lists T only). There is no registration or frame in this step.
- At step 10 both remain bound A but the active host is C; the same follows difference remains while the interest read is parked.
- At step 11 both finish C/C with only agent(C). H registers only agent(C); M registers T/V/agent(C) then both issue `unsubscribe C: T V`. No return to A is driven after its held read is released.
- The only frames were steps 2 and 3, **before** the return window. Both builds answered each `not shown, received,done`.

Cause from source: H's `extensions/envoy.ts:restartFollows`/`restoreLocalSessionState` removes B's carry before `recoverRegisteredInterests` can finish the held read. M has no `restartFollows` at a switch. `compare:entitled`, `judgeTokens` and the returned-session carried check retain A's R/T holder/record distinction; they do not waive it because the window is pending.

Classification: known unobserved return window, not a demonstrated lost frame and not a pass. V is B's carry; T overlaps A's recorded R entitlement and cannot be labeled foreign solely from M's provenance.
Next action: run the #194 probe, which stops on A, drives T, releases reads as known, runs a heartbeat and drives a fresh T.

### Seed 3 #188 — role-queue return window plus required grant-based answer

Exact sequence:

```text
start(holds,B records S) claim(S) unsubscribe childRemoval(T) claim(S) switch(new,B) switch(resume,A) reads(known,held)
```

Observed:

- Step 0 actually grants R:A and records A:R. The first S call at 1 is parked; the second S call at 4 is queued behind it.
- Step 2 is explicit unsubscribe(U); both answer `removed: []`. Step 3 answers `no child` for childRemoval(T). Neither cancels T/V ownership or removes a child that existed.
- Step 5 logs `unsubscribe A: T`, followed by B's accepted T/V registration. The first S claim is still parked.
- At steps 6 and 7 both builds are bound/active A/A, still holding `claim`. H's follows are `[agent(B)]`, M's are `[T,V,agent(B)]`. The agent(B) entry itself is the live view during pending rebind work, not evidence that A owns B's private inbox. Both follows and carried differences are reported at each step; carried lists T only.
- The `reads(known,held)` event does not prove a holder read is parked: `held` is still only `[claim]`.
- There is **no frame event anywhere in the original row**.
- Drain step 8 grants A:S twice and performs the same wire sequence on H/M: grant, T/V unsubscribe, R-lane unsubscribe, second claim/grant, accepted A T/V registration, R-lane unsubscribe. Both finish A/A with T/V/agent(A), granted S:A and recorded A:S.
- The first role call's answer differs: H reports its actual S grant with released R; M says nothing was claimed after A→A. The second S call succeeds on both.

Cause from source: `restartFollows` removes the previous session's role carry while `registrationState.roleMoves` is blocked by the first call. The eventual answer follows `envoy.ts:execute(setRole)` and `registration-state.ts:claimRole`; the head preserves the grant result across the refused registration continuation. The comparator explicitly names the host-left answer without accepting it as an empty verdict.

Classification: pending role-queue observation window for follows/carried; required grant-based answer for the named entry. No original delivery result exists at the differing point.
Next action: run the #188 probe, releasing both claims explicitly before a second frame. Do not convert the two held-claim steps into a new skip allowance.

### Seed 3 #342 — pending role call; a shared final dropped T remains visible

Exact sequence:

```text
start(clock,B records S) frame(U,now) switch(new,B) reads(unknown,held) claim(S) switch(none,C) switch(resume,A)
```

Observed:

- A:R and B:S are established by `409self`, not grants. A has a T delivery-clock entry; that clock is not an own-topic ledger record.
- Step 4 parks B's S call. At step 5 H registers C with agent(C), while M registers C with T/V/agent(C); C records no role. That earlier difference is foreign carry.
- At step 6 both are bound/active A/A, holding only `claim`. H follows `[agent(C)]`; M follows `[T,V,agent(C)]`. The reported carried entry is T. No holder read is yet shown as parked.
- The only driven frame is U at step 1; both skip it with `received,done`. There is no T frame at step 6.
- Drain step 7 has the same wire sequence: `claimed B S = grant`, `unsubscribe A: V`, accepted `register A: T agent(A)`, `unsubscribe B: T`, S-lane unsubscribe, `claimed A R = 409self`.
- Both finish A/A with only agent(A), while R:A is still the named holder and A still records R. Thus convergence does **not** establish that A's T obligation was preserved. In particular, an accepted T registration earlier in that drain does not prove the final local follow survives the later close.

Cause from source: pending `roleMoves` plus H's `restartFollows` explains the intermediate live-set split. The late-grant hand-back goes through `registration-state.ts:claimRole`/`moveHold`/`endRole` and `envoy.ts:closeSubjects`; the exact trace shows the shared final T omission, but no final T frame tests its delivery consequence.

Classification: unobserved return window; no head-only frame loss proved. The shared final state needs observation, not an equal-state pass claim.
Next action: #342 probe drives T at the window and again after explicit claim/read release and a heartbeat. A shared skip after release is evidence for shared required work, not a reason to loosen the comparator.

### Seed 5 #5 — role transition and catch-up registration, not pending/debt cancellation

Exact sequence:

```text
start(removed,B records S) claimed(grant) child(W) switch(new,B) frame(T,between) reads(unknown,held) claim(R) unsubscribe switch(fork,C)
```

Observed:

- The `claimed(grant)` at step 1 changes the default; it does not answer a pending claim. Step 2 registers child W for A. W is not a C parent follow and does not occur in the differing requests.
- Step 3 grants S:B after accepting B's T/V registration. Step 6 parks B's claim of R.
- Step 7 calls unsubscribe(U), not unsubscribe(T/V), and both return `removed: []` with no listener request. There is no subscribe(U), accepted U, or observed U debt anywhere in this row.
- Step 8 forks to C: both follow T/V/agent(C), remain with granted S:B and B's S record, and hold `claim` plus `holder`.
- The only unexplained entry is step 9 `requests`. Its exact differing subsection is:

```text
H[9].listener[0..8]:
claimed B R = grant
unsubscribe B: T V
unsubscribe B: notifications.role.S
register C: agent(C)
answer C: agent(C) = 200
claim C R
claimed C R = grant
register C: T agent(C)
answer C: T agent(C) = 200

M[9].listener[0..6]:
claimed B R = grant
unsubscribe B: T V
unsubscribe B: notifications.role.S
register C: T agent(C)
answer C: T agent(C) = 200
claim C R
claimed C R = grant
```

- Both finish C/C with granted/held R:C, C recorded R, and T/agent(C). The only original frame was T between at step 4, on B before the transition; both skipped it.

Cause: the T/V requests are `registration-state.ts:claimRole`/`moveHold`/`endRole`, `envoy.ts:closeSubjects`, and C's later `registerRoleTopics` continuation, not the U unsubscribe's `disown`. H records the held-role opening for its actual session (`envoy.ts` role-follow adapter), whereas M's adapter uses the shared live set. [INFERENCE] The observed first-registration/catch-up split follows that session scoping and the transition from S to R; the trace does not expose a frame between C's first registration and its own R grant.

Comparator disposition: the existing request comparison still reports this sequence. `compare:takeOut` already handles narrowly qualified catch-up registrations, but the raw verdict proves that its current conditions do not discharge this complete request order. No claim that a new allowance is necessary or authorized follows from that. Do not apply an unsubscribe(U) credit to the role transition, and do not grant broad continuing-lineage credit: the existing late-grant and continuing-grant controls distinguish those cases.

Classification: observed registration ordering/catch-up difference associated with role scoping, not demonstrated calling-session cancellation and not a proved entitled frame loss. Its exact comparator disposition remains unresolved on the permitted bytes.
Next action: retain the raw red request entry for parent review. No probe is added merely to restate the already observed final T follow or to silence this registration difference.

### Seed 5 #77 — required shared V loss, with U/call-scoping differences kept separate

Exact sequence:

```text
start(clock,S names only V) claim(S) subscribe reads(known,known) reads(unknown,held) switch(fork,C) park subscribe(T) answer(403V) move(A)
```

Observed:

- A starts with R:A holder/record and T clock, but no actual R grant. Step 1 parks A's S call.
- A's U subscribe at 2 is accepted for A. It is not transferred to C by the fork. H registers C with only agent(C) at 5; M registers C with T/U/agent(C).
- C explicitly subscribes T at 7. H sends T/agent(C), M T/U/agent(C). `answer(403V)` at 8 is an actual **200** in both logs because neither registration contains V. H answers T added, M answers T already; the latter comes from M's foreign carry, not a preexisting C own subscribe.
- Step 9 silently moves the active host to A; both builds stay bound C.
- Drain 10 logs `claimed A S = grant` in both. H additionally logs `unsubscribe A: T`; neither build logs any registration containing V, or a later actual C claim/grant of S.
- Final H is bound C / active A with T/agent(C); M is bound C / active A with T/U/V/agent(C). Both actual-grant and holder maps include S:A, and both transcripts still record A:R rather than an S adoption here.
- The comparator reports `10 follows`. No frame of V, T or U was driven in the original row.

Separate conclusions:

1. U in M's C set is A's accepted own U carried into C, not a C entitlement. Its absence on H is authorized isolation.
2. T becomes C's own accepted topic at 8. It remains followed on H at the drain, so the original row does not show loss of that newly acquired topic.
3. M places V in C's live set through the unscoped role-follow callback. H's adapter scopes A's opening to A's saved local state instead. That observation does not establish a durable V registration on either build: none appears.
4. The late A:S grant and missing V wire follow remain the main-shared part-2 work explicitly retained by the governing grouped decision. `registration-state.ts:claimRole` adopts the late hold; `envoy.ts`'s scoped follow adapter does not itself register a different bound session. Final drain does not revisit A to settle its obligation.
5. The comparator's bound-session view can retain C's earlier lineage when judging the late grant (`compare:grantedTo`, follows-view reconstruction). This is why blanket foreign credit would be especially unsafe here: it could also hide the continuing-grant negative control. No such credit was added.

Classification: required main-shared part-2 loss, not waived by live-set convergence or by labeling M's V as carry. The V delivery consequence in this exact trace remains unexercised.
Next action: preserve #77 in the part-2 repair and keep the separate main-shared 503-before-switch requirement. Neither is used to forgive cancellation/recovery regressions, and neither was retested by this worker.

### Seed 5 #117 — not cancellation; unresolved first-registration entitlement

Exact sequence:

```text
start(clock,B records S) subscribe(O) switch(resume,B) reads(unknown,unknown) claimed(409self) reads(held,held) reads(known,unknown) switch(resume,A) switch(resume,B) subscribe(T) claim(S)
```

Observed:

- A begins with recorded/holder R:A and T clock, no actual grant. At 1 A accepts a local follow of agent(B) (`O`). That is not a T subscribe.
- B's step 2 T/V registration is accepted and S claim answers `409self`; there is still no actual grant. Steps 3, 5 and 6 only change/read modes; no read remains held when step 7 finishes. `claimed(409self)` at 4 answers no parked claim.
- At A's return step 7, H and M both finish A/A with only agent(A), no held requests, and the same holder/record maps. The wire logs differ only in their first registration and answer:

```text
H[7].listener[0..4]:
register A: agent(A)
answer A: agent(A) = 200
claim A R
claimed A R = 409self
unsubscribe A: T V

M[7].listener[0..4]:
register A: T V agent(A)
answer A: T V agent(A) = 200
claim A R
claimed A R = 409self
unsubscribe A: T V
```

- Step 8 similarly returns to B; both register only agent(B), answer S `409self`, and unsubscribe T/V.
- Only at step 9 does B make its own subscribe(T), accepted on both. Step 10 parks S; drain 11 grants S:B and registers T/V, with identical final B follows.
- No unsubscribe/removal event occurs anywhere in this sequence, and no frame is driven.

Cause: H's `restartFollows` does not borrow B's live T/V on A's return. `recoverRegisteredInterests` cannot reopen the role from an unknown holder read; `settleRoleTopics` later removes role topics not in the live set. M briefly sends B's carried T/V in A's first registration before removing them too. These paths do not call the unsubscribe tool's `disown`.

The comparator already excuses V as foreign but reports T in `7 requests` and `7 carried`. `compare:rolesAt`/`judgeTokens` judges the **first registration** using A's recorded R/holder fact and that registration's T tokens, not just the end-of-step follows. That protects a real entitled T from being hidden by a later same-step recovery or removal; the existing first-registration own-U negative control checks the same principle.

Classification: unresolved entitlement/classifier question, not an authorized cancellation and not a proved head-only frame loss. Final equality is insufficient, and deleting A's R entitlement to make this row green would widen the role rule.
Next action: #117 probe drives T after this exact return, then restores known holder reads and runs a heartbeat before a second T frame. It cannot observe a frame between the first HTTP registration and the same-step unsubscribe; that narrower substep is not exposed by the permitted event vocabulary. Keep the raw first-registration difference even if the added frame snapshots match.

### Seed 5 #261 — removal of A's foreign U in M's B; no B debt to cancel

Exact sequence:

```text
start(own,B records S) claim(R) reads(unknown,unknown) childRemoval(T) reads(held,held) switch(fork,B) reads(held,known) frame(T,now) unsubscribe move(C)
```

Observed:

- Step 0 accepts A's own U. Step 1 parks A's R claim. No B subscribe(U) exists.
- The fork at 5 binds both builds to B and parks an interest read alongside the claim. H follows only agent(B); M follows U/agent(B). M's U is A's own accepted topic carried into B; a fork transfers neither that own follow nor its debt.
- Step 7 actually drives T in this window. Both answer `not shown, received,done`; there is no actual R grant yet, and B's S opening is not recovered. This is an observed equal **T** frame result, not a U-delivery probe.
- At step 8 H answers unsubscribe(U) with `removed: []` and sends no listener request. M answers `removed: [U]` and sends:

```text
M[8].listener[0]: unsubscribe B: U
M[8].listener[1]: register B: agent(B)
M[8].listener[2]: answer B: agent(B) = 200
```

- At step 9 the active host silently becomes C while both remain bound B. Drain 10 grants R:A. H stays with agent(B); M adds T to its B live set. Neither logs a T registration at drain. That later live T is another unscoped late-role follow, not evidence B or C acquired A's R grant.

Cause: H's `restartFollows` removes A's U on the fork; explicit unsubscribe(U) subsequently finds no B U to remove. M's shared followed set still has it, so its real unsubscribe and re-registration are work H does not need. `envoy.ts:execute(unsubscribe)` calls `disown(B,[U])`, but no observed pending/owed B U was created.

Comparator disposition: existing foreign-token and carried-answer rules correctly distinguish U's ownership and normalize the removed/none tool answers. The request verdict remains red: the take-back branch recognizes the foreign unsubscribe, but its registration credit requires `lastRegistered(B)` and there is no preceding H B registration (B's opening is parked). That existing precondition is absent. A general 'empty first registration' or future-step credit would be a new allowance, not use of the existing rule.

Classification: already-authorized removal of foreign carry, with a current comparator coverage limit; not cancellation of the calling session's own pending/debt. No head-only entitled loss is proved by the observed frames.
Next action: parent can record this exact causal classification without changing the comparator. If request normalization is later proposed, it must be an independently justified, causal rule with its own first-registration and unrelated-step negatives; this report requests no such change.

### Seed 5 #359 — role-queue window, not a held read or a delivered child

Exact sequence:

```text
start(clock,B records S) claim(R) claim(S) switch(new,B) switch(new,C) child(W) switch(resume,A) claimed(409self) switch(resume,B) switch(resume,C) read(known)
```

Observed:

- Start has R:A holder/record from `409self`, not a grant. Step 1 parks R; S at 2 queues behind it.
- Step 3 accepts B's T/V registration; the role queue remains blocked. Step 4 binds C without a new registration. At 5 child(W) **throws** `the parent session has no open Envoy relay` on both builds. No child was successfully acquired, so W supplies no child entitlement to erase.
- At steps 6 and 7 both are bound/active A/A. H follows `[agent(B)]`, M `[T,V,agent(B)]`. Step 7 releases the first R call as `409self`, which is refused, and starts the second parked S call. The pending kind remains `claim`, not interest/holder.
- The follows and carried(T) fields differ at each of 6 and 7. There is no frame event in this sequence.
- Step 8 returns to B: H restores T/V/agent(B), matching M. At step 9 C loses those role subjects on H, whereas M retains them during the pending role queue. These are distinct from the reported A/R-T overlap.
- Drain 11 grants S:A, removes that A grant/lane, and both finish C/C with only agent(C), R:A still a holder and A still recording R. M's first C registration carries T/V and is later taken back; H never carries them in C's registration.

Cause: `envoy.ts:rebind` synchronously restarts follows before its queued `reconcile`; `registrationState.roleMoves` still waits for the earlier calls. `compare` preserves the A/R-T holder/record overlap rather than treating every stale-looking topic as foreign.

Classification: unobserved role-queue return window; no frame loss or recovered pass was demonstrated at the differing A steps. The original `read(known)` at 10 does not release a claim and proves no successful read of A.
Next action: #359 probe drives T after the second S call starts, releases that call as grant, restores known reads, and runs a heartbeat before a fresh T frame.

## All named-answer rows

Every named difference is the **same class**: a role_set call left by the host, then answered after the host returned to that call's session.
Each differing H success has an actual matching `claimed <session> <role> = grant` in the listener log.
Main reports `the session moved from X to X ... nothing was claimed` with `isError` for that same call.
This is not a grant inferred from a holder read, transcript entry, or follows list.

| Seed,row | Exact scenario | Differing call | Grant and answer step | Head detail |
| --- | --- | --- | --- | --- |
| 1,0 | `start(opened,B records S,S names only V) heartbeat claim(S) read(unknown) frame(T,before) park reads(unknown,known) switch(resume,B) claim(R) switch(none,A) answer(403U)` | A call 2, S | 11 drain | S, follows V |
| 1,41 | `start(clock) claim(S) switch(new,B) child(W) park childRemoval(T) subscribe(O) frame(T,between) answer(403U) switch(resume,A) claim(S)` | A call 1, S | 11 drain | S, follows T/V |
| 1,53 | `start(removed,B records S,S names only V) claim(R) subscribe(P) switch(new,B) switch(resume,A) subscribe child(W)` | A call 1, R | 7 drain | R, follows T |
| 1,63 | `start(holds,S names only V) hold claim(S) park reads(unknown,known) answer(403V) switch(resume,B) reads(held,unknown) answer(403U) switch(resume,A) claim(R)` | A call 2, S | 11 drain | S, released R, follows V |
| 1,339 | `start(holds,B records S,S names only V) hold answer(lost) claim(S) subscribe switch(resume,C) switch(resume,A) unsubscribe park answer(lost)` | A call 3, S | 10 drain | S, released R, follows V |
| 2,58 | `start(removed) switch(new,C) switch(new,B) claim(S) move(A) switch(resume,C) switch(resume,B) read(known) claimed(grant)` | B call 3, S | 8 claimed(grant) | S, follows T/V |
| 2,108 | `start(own,B records S) frame(T,before) reads(known,unknown) reads(known,unknown) switch(none,C) claim(S) switch(none,B) switch(resume,C)` | C call 5, S | 8 drain | S, follows T/V |
| 3,159 | `start(clock,S names only V) frame(T,now) reads(known,unknown) switch(new,C) claimed(409self) claim(S) childRemoval(T) switch(none,A) childRemoval(W) switch(resume,C)` | C call 5, S | 10 drain | S, follows V |
| 3,188 | `start(holds,B records S) claim(S) unsubscribe childRemoval(T) claim(S) switch(new,B) switch(resume,A) reads(known,held)` | A call 1, S | 8 drain | S, released R, follows T/V |
| 3,387 | `start(removed,S names only V) reads(held,known) reads(unknown,unknown) claim(S) heartbeat switch(fork,C) move(B) park switch(resume,A) answer(lost)` | A call 3, S | 10 drain | S, follows V |
| 5,123 | `start(opened,B records S) claim(S) switch(new,C) unsubscribe subscribe(O) switch(resume,A)` | A call 1, S | 6 drain | S, follows T/V |

For 1,0 and 1,41, the additional later refused claim answers are equal on both builds.
For 1,63 the subsequent successful R answer is equal on both.
For 3,188 the second S answer is equal on both.
The named verdict stores whole answered arrays; those companion answers are not extra named defect classes.

All eleven rows have equal final actual grants, holders and recorded-role maps between H/M.
Seed 2 #108 additionally ends with A's U carried in M's C live set, but not H's. That U belongs to A from `start(own)` and is an authorized foreign-carry removal, not a named-answer defect.
The other ten rows have equal final live follows too; equal end state is not being used to waive the separate #188 window.

Source cause: `extensions/envoy.ts:execute(setRole)`, lines 7233–7240, retains an actual `claimed.claimed` result when a later registration continuation is refused by the old visit. `src/registration-state.ts:claimRole` uses the listener grant and the call's session; `registerRoleTopics` remains visit-fenced. Main's corresponding setRole awaits that continuation directly and reports the old-visit refusal as nothing claimed.
`test/role-differential.ts:compare` names such answers through `hostLeft`/`OUTCOMES.leftCall` (lines 1551–1582); the seeded assertion still rejects the nonempty named array.

Disposition: H's grant-based answer is required by architect decision 2a0e997b. Do not change it back to M's misleading refusal to make the seeds green, and do not silently normalize the named array to empty. The parent should publish these as classified required differences with the raw red assertions intact.

## Probe rows, reuse and predicted outcomes

Changed only the allowed scratch file, by appending `SEED_CAUSAL_WINDOWS` and the `seed-causal return-window probes` group.
No existing row, assertion, import, model, comparator, generator, runner, main-build file, production file or changelog was altered.
Existing row48, goal control, continuing-grant, child, acquired-topic-frame and take-back negative controls remain as written.

Reused: `Scenario`, `Step` observations, `useRoleDifferential().both`, `compare`, `inRow`, the existing event vocabulary (`frame`, `reads`, `claimed`, `heartbeat`) and the current final-drain path.
Inspected before writing: `REVIEWED` (notably 12/18/20/22, 37/40/42/44/45/48), `FIXED`, `JUDGED`, `SEED_2_313`, `CLAIM_ABA`, the first-registration own-U control, holder control, goal control and the four grouped corrupted-main tests.
No second ownership model or new general helper was added.

The probes log one `seed-causal <JSON>` line containing their full H/M steps, current comparator verdict, `windowAt`, and `beforeDrain`.
They assert frame-event setup, exact H/M frame-fate equality at the two driven points, and an empty held array/settled flag at final drain.
They do **not** assert an empty comparator verdict or erase existing named differences.
A mismatch fails with the two frame results; an identical `no relay` or identical skip is only a bounded observation, not an entitlement-preservation pass.
The second frame is a new identity, **not redelivery of the first skipped frame**, so later delivery cannot make a first-frame `done` harmless.

| Probe | Frame steps | Explicit completion before second frame | Prediction, not run |
| --- | --- | --- | --- |
| 2 #194 | 10 and 13 | reads known/known, heartbeat; host stays A instead of leaving for C | [INFERENCE] A's relay should already be open before its parked interest read; H/M may share restored consumer-clock T despite different live follows. A head-only `done` is a real new observation; no pass is predicted from the raw follows gap alone. |
| 3 #188 | 8 and 13 | both S claims grant, known reads, heartbeat | [INFERENCE] The queued rebind may have no active A relay in the window; that would produce `no relay` equally. After explicit settlement, both should follow and deliver T under S:A. |
| 3 #342 | 7 and 11 | B's S grant, known reads, heartbeat on A | [INFERENCE] The window may have no active A relay while its pass queues. The post-release T observation matters because the original drain ends without T on **both** builds. A shared skip is not evidence of preservation. |
| 5 #117 | 8 and 11 | known holder/interest reads, heartbeat on A | [INFERENCE] The first frame may be skipped by both after the observed T/V unsubscribe. Known-holder recovery should make the later T observable if the outstanding role opening is retried; the probe prints whether that actually happens. No assertion about a same-step first-registration gap is possible here. |
| 5 #359 | 8 and 12 | second S claim grant, known reads, heartbeat on A | [INFERENCE] The first frame may have no relay while A's rebind waits. After explicit settlement both should deliver T under A's actual S grant. |

These are deliberately observations to acquire, not fabricated green or red outcomes.
A matching frame pair with a shared loss does not close the row's outstanding entitlement question.
A head-only missed frame where M delivers must be kept as a finding; do not add a wait-window comparator exception to accept it.

## Exact parent-run commands

Run serially from:

```text
/legion/scratch/tmp/infra9352.r17/wfix13157/packages/pi-envoy
```

All five new probe rows, with full raw JSON logged by each row:

```sh
flock /legion/scratch/tmp/infra9352.build.lock bun test --timeout 50000 extensions/role-differential.test.ts --test-name-pattern 'compares a driven T frame before and after release'
```

Individual probes, if a failure needs isolation (do not rerun solely to confirm an already supplied failure):

```sh
flock /legion/scratch/tmp/infra9352.build.lock bun test --timeout 50000 extensions/role-differential.test.ts --test-name-pattern 'seed 2 #194, A returning behind a held interest read'
flock /legion/scratch/tmp/infra9352.build.lock bun test --timeout 50000 extensions/role-differential.test.ts --test-name-pattern 'seed 3 #188, A returning behind two role calls'
flock /legion/scratch/tmp/infra9352.build.lock bun test --timeout 50000 extensions/role-differential.test.ts --test-name-pattern "seed 3 #342, A returning while B's role call waits"
flock /legion/scratch/tmp/infra9352.build.lock bun test --timeout 50000 extensions/role-differential.test.ts --test-name-pattern "seed 5 #117, A's known interest row with an unknown holder"
flock /legion/scratch/tmp/infra9352.build.lock bun test --timeout 50000 extensions/role-differential.test.ts --test-name-pattern 'seed 5 #359, A returning while its second role call waits'
```

Preserved narrow comparator controls (not a whole-module suite):

```sh
flock /legion/scratch/tmp/infra9352.build.lock bun test --timeout 50000 extensions/role-differential.test.ts --test-name-pattern "reviewed order (42,|44,|45,|48,)|the take-back pairing control|the goal control|another session's tool ownership cannot excuse|a formerly foreign topic's frame|a take-back credit cannot hide|a return's first registration without"
```

If the parent requires raw reruns of the three request-classification rows, these commands select only those rows and retain the original red assertions. Predicted from the completed input: #5 reports `9 requests`; #117 reports `7 requests` and `7 carried`; #261 reports `8 requests`.

```sh
ROLE_DIFFERENTIAL_SEED=5 flock /legion/scratch/tmp/infra9352.build.lock bun test --timeout 50000 extensions/role-differential-part-1.test.ts extensions/role-differential-part-3.test.ts extensions/role-differential-part-7.test.ts --test-name-pattern 'sequence (5|117|261) differs'
```

The required part-2 #77 raw row remains separately selectable; this does not implement or accept its repair:

```sh
ROLE_DIFFERENTIAL_SEED=5 flock /legion/scratch/tmp/infra9352.build.lock bun test --timeout 50000 extensions/role-differential-part-2.test.ts --test-name-pattern 'sequence 77 differs'
```

Parent formatting/typecheck of the scratch additions, if required by the parent's final batch (unrun here):

```sh
flock /legion/scratch/tmp/infra9352.build.lock bun x --no-install biome check extensions/role-differential.test.ts
flock /legion/scratch/tmp/infra9352.build.lock bun run typecheck
```

## Handoff and limits

Files written:

- This report: `/legion/scratch/tmp/infra9352-joint.CBBnv5/13157-seed-causal.md`.
- Appended five probes to `/legion/scratch/tmp/infra9352.r17/wfix13157/packages/pi-envoy/extensions/role-differential.test.ts`.

No product fix is claimed, no suite is called passing, no comparator allowance was changed, and no pass-rate estimate is made.
The exact microstep between #117's registration and its same-step unsubscribe is not expressible with the allowed vocabulary; this remains an evidence limit, not a reason to change the runner or suppress the carried-T difference.
#5's residual request matching and #117's first-registration entitlement remain unresolved comparator classifications under the existing rules.
The four original windows remain unobserved until the parent runs the added rows, and equal `no relay` results would leave their delivery question unobserved even then.
The shared #77 V loss, shared 503-before-switch loss and any shared post-release T loss remain required work in the governing plan, not waivers.

This worker made only finite read/search/count commands and the permitted writes. No build/test/lint/formatter, index, subagent, CI read/poll/watch, commit or push was started; no worker-owned process remains running.
