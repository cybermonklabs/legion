# #13157 return-window repair: parent verification required

The production change and three focused regression rows are authored. No build, test, lint, typecheck, formatter, Gazelle, CI read, commit or push was run. No worker-owned job or service is running.

## Source diagnosis

The existing role-opening owner must retain A's T; T must not become an own-topic debt.

The supplied #117 failure is consistent with this source path:

1. `packages/pi-envoy/extensions/envoy.ts:restartFollows` saves A's currently followed opening subjects in `leftRecords[A].local` when A leaves. Before this change it did not save the opening's role name.
2. B opens S, replacing the single live `roleTopicFollows` opening. On A's return, `restartFollows` restores a saved role-named local subject only when `openingWants(A, subject)` still holds. The live opening now belongs to B, so that test excludes T. This correctly prevents borrowing B's opening, but leaves recovery responsible for A's own previous opening.
3. `sessionTopics` classifies T from A's known row as `role`, not `follow`. The delivery-clock record does not make it an own topic. Consequently the ordinary recovery subscribe/owe loop does not recover T.
4. `recoverRegisteredInterests` obtains wanted R from A's role record. Its previous opening condition required a known holder read. An unknown holder therefore prevented `roleTopicFollows.open(R, A)` despite A's saved opening subjects and known row.
5. A's first registration then omits T. `sendRegistrationNow` passes that followed set to `registerWithRelay`; the relay registration updates the consumer's delivery follows. `settleRoleTopics` subsequently closes B's mismatched opening and removes role topics absent from the live followed set. Neither step reconstructs A's prior opening.

This is not an unsubscribe/debt-cancellation defect: the supplied #117 prefix has no unsubscribe or replay-removal operation. It also does not establish a new R grant: `409self` names a holder but does not adopt a fresh hold (`src/registration-state.ts:claimRole`). B's V is not A's topic.

### Supplied runtime evidence, not rerun here

The brief reports the parent's command:

```sh
flock -o /legion/scratch/tmp/infra9352.build.lock bun test --timeout 50000 extensions/role-differential.test.ts --test-name-pattern 'compares a driven T frame before and after release'
```

The reported result is 3 pass, 2 fail. At seed 5 #117's first driven T frame, HEAD reports `not shown, received,done` while frozen main reports `shown, received`. At the second frame after known reads and heartbeat, both report `not shown, received,done`. Seed 3 #342 differs in the safe direction: HEAD shows the post-release T and main skips it. This worker neither reran those failures nor claimed that their equality assertions now pass.

## Changed files

### `packages/pi-envoy/extensions/envoy.ts`

- `restartFollows`, at the existing `leftRecords.set` call, saves `openedRole` only when the live opening belongs to the session being left. The added assignment is at line 1077 in the authored file.
- The existing `leftRecords` value type now includes that exact role-name provenance alongside `local` and `own`.
- `recoverRegisteredInterests` permits the existing `roleTopicFollows.open` operation through an unknown holder read only when all of these facts hold:
  - the interest-row read is known;
  - this session's saved `openedRole` equals its currently desired role;
  - every expanded configured subject of that role is still in this session's saved local set;
  - every such subject is present in this session's known listener row.
- The prior known-holder branch is unchanged. A known different holder cannot use the new branch. Unknown interest rows cannot use it either.

The existing role-opening object still owns T and its `onlyRole` classification. No new grant, independent opening map, own-topic debt, ledger entry, comparator exception, partial-role reopening or retry path was added.

### `packages/pi-envoy/extensions/registration-retry.test.ts`

Tests were authored before the production edit. They reuse `withToolTopics`, `withRoleTopic`, `clockRecords`, `registrationsOf`, `parkClaim`, the actual extension tools, and the rig's actual relay-frame path.

The table beginning at line 3246 adds:

- `present`: A has a role-derived T and a clock record but no own-topic record; B fully opens its overlapping T/V role; A returns with its row known and holder unknown. A's first registration must include T, a driven T frame must be shown, V must be neither followed nor registered nor shown, and T must remain absent from the own-topic record. A subsequent granted move to a role without T, followed by registration, must stop following and showing T. This checks that preservation did not turn T into an own follow.
- `absent`: the same saved prior opening and clock exist, but A's known row omits T. A must not restore or show T, and must not borrow V.
- `different-holder`: the row contains T, but the holder read positively names another session for R. A must not restore or show T, and must not borrow V.

The holder-read fixture now accepts an explicit role-to-holder map as well as `unknown`, solely to express the known-different-holder control. Its existing claim-answer behavior is unchanged: these startup/return attempts still answer `409self`; the role-ending check uses the existing held-claim release that grants a real claim.

### This report

`/legion/scratch/tmp/infra9352-joint.CBBnv5/13157-window-fix-report.md` records the diagnosis, scope and unrun verification commands.

## Reused owner and preserved invariants

- Prior-opening provenance stays in the existing session-keyed `leftRecords` entry. Only `roleTopicFollows.open` establishes the current role-derived follows.
- A remembered role name alone is insufficient. The complete configured subject set must be supported by both A's saved local state and A's known row before the unknown-holder branch can preserve it.
- Delivery clocks date an eligible follow; they do not authorize one.
- Unknown is not absence and not a grant. The known-holder path, `claimRole` and refusal handling are unchanged.
- T remains role-only and is removed when its role opening ends. B's role name and V cannot become A's prior opening or own-topic record.
- `openingWants` scoping, all `onlyRole` ownership guards, pending-follow acceptance/cancellation, `disown`, owed-map cleanup, replay-removal timing and forgetting-agent debt cancellation are unchanged.
- `interestRowCheck`, `roleRowCheck`, visit fencing, task guards and the existing unknown-row recovery schedule are unchanged.
- All inherited grouped repairs at `9cd6f8f06364497ef25323cb25ed0ec41d9713fd` remain in place. No scratch harness, comparator, generator, frozen-main file or other worktree was written.
- Seed 5 #77 and the shared 503-before-switch loss remain separate required part-2 work. This patch does not waive either or attempt to repair them.

## Exact parent-run verification

Run these commands serially from:

```text
/legion/scratch/tmp/infra9352.r17/wfix13157/packages/pi-envoy
```

### Narrow red/green selection

Use the same selection for red and green. The red source is `envoy.ts` from `9cd6f8f06364497ef25323cb25ed0ec41d9713fd` with the authored test file/fixture changes present; the green source is the current authored `envoy.ts`. Parent owns materializing the red source without overwriting the final working copy. No baseline materialization was performed by this worker.

```sh
flock -o /legion/scratch/tmp/infra9352.build.lock bun test --timeout 50000 extensions/registration-retry.test.ts --test-name-pattern "a return preserves only its prior role opening's known row subjects"
```

Expected red, inferred from the source rather than run: `present` fails because the first registration omits T, the local follow is missing and its driven frame is not shown. `absent` and `different-holder` are negative controls expected to pass on the old source. Expected green: all three rows pass; `present` shows T but not V, keeps T out of the own-topic record, and stops showing T after the real role change. These are expectations, not claimed results.

### Reached cancellation, recovery and opening controls

```sh
flock -o /legion/scratch/tmp/infra9352.build.lock bun test --timeout 50000 extensions/registration-retry.test.ts --test-name-pattern "a listener-recovered topic survives a second departure and return|a failed role-topic claim cannot regain cancelled ownership|a role-topic claim cancelled while its registration waits|a tool call after a silent move does not change the left session's role opening|a return whose read of the role's holder fails|a hold that a 409 naming the claimant moved|a role claimed for a session the host left|a return preserves only its prior role opening's known row subjects"
```

### Driven #117 observation after the changed source

```sh
flock -o /legion/scratch/tmp/infra9352.build.lock bun test --timeout 50000 extensions/role-differential.test.ts --test-name-pattern "seed 5 #117, A's known interest row with an unknown holder"
```

Inspect both printed frame results and the first registration, not just this scratch test's exit status. Expected from the source: HEAD preserves and shows the first T, registers no V, and continues to preserve its R-derived T on the next heartbeat. Frozen main is unchanged; the supplied run skipped the second frame there. Therefore this scratch equality assertion may remain red in the safe direction after HEAD is repaired. Do not regress HEAD to equality, edit the scratch assertion, or add a comparator allowance to make it pass. The focused production regression is the direct acceptance check for the repaired window.

### Parent formatting/typecheck selection

```sh
flock -o /legion/scratch/tmp/infra9352.build.lock bun x --no-install biome check extensions/envoy.ts extensions/registration-retry.test.ts
flock -o /legion/scratch/tmp/infra9352.build.lock bun run typecheck
```

These commands are unrun recommendations for the parent's final batch, not a statement that formatting or types pass.

## Decisions and evidence limits

Main explicitly directed the role-derived repair shape: retain the exact prior role in the same `leftRecords` entry, require the complete configured subject set in saved-local and known-row evidence, use the existing opening owner, and do not broaden to partial role openings. This implements that shape.

The requested CodeGraph lease check printed no warm lock. The first `explore` query reported that this worktree has no index; source exploration continued with reads/searches, without building or syncing an index.

No new test was executed and the changed behavior was not exercised in this worker, as the assignment forbids checks. Red/green expectations above are source-derived and still need the parent's runs. The only runtime failure evidence used is the parent's supplied observation. No pass claim, CI claim, full-suite claim or permanent-loss claim is made.

The allowed write scope excludes documentation and changelog files. Existing architecture invariants were read and are intentionally unchanged: the repair restores role-derived ownership under those invariants rather than changing them. Main owns any grouped changelog/record update.
