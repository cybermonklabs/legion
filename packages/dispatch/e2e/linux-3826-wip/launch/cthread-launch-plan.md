# c-thread of record: launch plan

Inputs:
- base9 = `a1f2e5b204922a368f043d1c300e98aa3b0345a7`. Its `packages/dispatch/e2e` is identical to d5afd6b9 (`git diff --stat` is empty).
- HEAD = the final native head (40 hex characters).
- Frozen B = `b5d250267c3126086841c5cf2901874bfeb7a212`.

Before any launch, check that HEAD carries the same e2e. Exit 0 means base9 still holds; otherwise build base10 first:
`git diff --quiet d5afd6b9ebdf2ed4a764f81b59131db79d94b164 HEAD -- packages/dispatch/e2e`

Run every command from `/legion/scratch/tmp/agent-infra-main`, with `D=/legion/scratch/tmp/jobs/cthread-final` (`mkdir -p $D`). Jobs 1–3 are independent: launch them together.

## Job 1: base recording at base9

```
bash legion/remote-test/legion-remote-test.sh --ref a1f2e5b204922a368f043d1c300e98aa3b0345a7 --browser --namespace builds-linux --class build-nosandbox-spot --project linux --cpus 6 --mem 12Gi --deadline 7200 --artifacts /work/out --title 'LINUX-3826 c-thread base recording base9' --out $D/base.log --sh 'bun install --frozen-lockfile --ignore-scripts && cd packages/dispatch && bun run build:contracts && bun run build:web && DISPATCH_E2E_THREAD_PARITY_BUILD=base DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output /work/out/results e2e/inbox-thread-parity.e2e.ts'
```

## Job 2: candidate single-build at HEAD

```
bash legion/remote-test/legion-remote-test.sh --ref HEAD --browser --namespace builds-linux --class build-nosandbox-spot --project linux --cpus 6 --mem 12Gi --deadline 10800 --artifacts /work/out --title 'LINUX-3826 c-thread candidate single-build' --out $D/candidate.log --sh 'bun install --frozen-lockfile --ignore-scripts && cd packages/dispatch && bun run build:contracts && bun run build:web || exit 3; rc=0; PG=/usr/lib/postgresql/18/bin; DISPATCH_E2E_THREAD_PARITY_BUILD=candidate DISPATCH_E2E_PG_BIN=$PG bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output /work/out/results e2e/inbox-thread-parity.e2e.ts; s=$?; echo "STEP parity exit $s"; [ $s -eq 0 ] || rc=1; DISPATCH_E2E_PG_BIN=$PG bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output /work/out/document-place e2e/inbox-document-place.e2e.ts; s=$?; echo "STEP document-place exit $s"; [ $s -eq 0 ] || rc=1; DISPATCH_E2E_PG_BIN=$PG DISPATCH_E2E_PROCESSES=2 INBOX_ASK_MOVES=on bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output /work/out/moves e2e/inbox-ask-view-moves.multiprocess.e2e.ts; s=$?; echo "STEP moves exit $s"; [ $s -eq 0 ] || rc=1; DISPATCH_E2E_PG_BIN=$PG DISPATCH_E2E_PROCESSES=2 INBOX_ASK_MOVES=no-view-flush bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 --output /work/out/moves-control e2e/inbox-ask-view-moves.multiprocess.e2e.ts; s=$?; echo "STEP moves-control exit $s (control: must be nonzero)"; [ $s -ne 0 ] || rc=1; exit $rc'
```

## Job 3: two-process run at HEAD against frozen B

```
bash legion/remote-test/legion-remote-test.sh --ref HEAD --browser --namespace builds-linux --class build-nosandbox-spot --project linux --cpus 6 --mem 12Gi --deadline 10800 --artifacts /work/out --title 'LINUX-3826 c-thread frozen-B two-process' --out $D/twobuild.log --sh 'bun install --frozen-lockfile --ignore-scripts && git fetch --unshallow --filter=blob:none --no-tags origin && git fetch --filter=blob:none --no-tags origin tag legion-envoy-v30.11.0 && packages/envoy/scripts/build-dispatch-build.sh --commit b5d250267c3126086841c5cf2901874bfeb7a212 --out /work/base-dispatch && cd packages/dispatch || exit 3; rc=0; export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_RUM_FIXTURE=1 DISPATCH_E2E_BINARY_B=/work/base-dispatch/envoy-dispatch DISPATCH_E2E_WEB_DIST_B=/work/base-dispatch/web; DISPATCH_E2E_THREAD_PAINT_CENSUS=1 bun run e2e:multiprocess -- inbox-thread-old-client.multiprocess --project=chromium --workers=1 --retries=0 --output /work/out/old-client; s=$?; echo "STEP old-client exit $s"; [ $s -eq 0 ] || rc=1; DISPATCH_E2E_THREAD_PAINT_CALIBRATION=1 bun run e2e:multiprocess -- inbox-thread-old-client.multiprocess --project=chromium --workers=1 --retries=0 --grep "identical-build native-paint calibration" --output /work/out/calibration; s=$?; echo "STEP calibration exit $s"; [ $s -eq 0 ] || rc=1; exit $rc'
```

## Staging the three artifact sets (in the pod; storage copies only)

Fill in the run ids R1, R2, R3 that Jobs 1–3 print. HEAD12 is the first 12 hex characters of HEAD.

```
S=gs://<build-bucket>/in/legion/LINUX-3826/cthread-HEAD12
for p in base:R1 candidate:R2 twobuild:R3; do n=${p%%:*}; r=${p#*:}; gcloud storage cp --if-generation-match=0 gs://<build-bucket>/out/legion/$r/artifacts.tar.gz $S/$n.tar.gz && gcloud storage objects describe $S/$n.tar.gz --format='value(generation)'; done
```

Take each SHA-256 from its Job log's line `--artifacts: /work/out packed, N bytes, sha256 <X>`. A gs-to-gs copy keeps the bytes, and the pod checks the hash again before the command runs.

## Job 4: compare, controls, PNG check and units, over the three sets

```
bash legion/remote-test/legion-remote-test.sh --ref HEAD --namespace builds-linux --project linux --cpus 4 --mem 12Gi --deadline 3600 --artifacts /work/out --title 'LINUX-3826 c-thread compare and controls' --out $D/compare.log --input base.tar.gz=legion/LINUX-3826/cthread-HEAD12/base.tar.gz#GEN1@SHA1 --input candidate.tar.gz=legion/LINUX-3826/cthread-HEAD12/candidate.tar.gz#GEN2@SHA2 --input twobuild.tar.gz=legion/LINUX-3826/cthread-HEAD12/twobuild.tar.gz#GEN3@SHA3 --sh 'bun install --frozen-lockfile --ignore-scripts && cd packages/dispatch && bun run build:contracts || exit 3; for n in base candidate twobuild; do mkdir -p /work/sets/$n && tar -xzf "$RT_INPUTS/$n.tar.gz" -C /work/sets/$n || exit 3; done; rc=0; B=/work/sets/base/out/results; C=/work/sets/candidate/out/results; P=/work/sets/twobuild/out/old-client; O=/work/out/compare; mkdir -p $O; judge() { n=$1; want=$2; shift 2; bun e2e/acceptance/inbox-thread-parity-compare.ts "$@" > $O/$n.out 2>&1; s=$?; echo "JUDGE $n exit $s want $want"; [ $s -eq $want ] || rc=1; }; judge base-self 0 $B $B --base; judge plain 0 $B $C; judge corrected 0 $B $C --correction=selected-agent-current --selected-proof=$P; judge expected 0 $B $B --expected-candidate $O/expected.json; for c in drop-descendant drop-answer other-branch reader-excerpt own-refresh missing-action forbidden-action mount-read wrong-read-set; do judge control-$c 1 $B $O/expected.json --control=$c $O/$c.json; done; for c in selected-blank selected-stale selected-withdrawn selected-deleted selected-access selected-not-found selected-unavailable selected-reader selected-other-conversation selected-cross-reader proof-oracle proof-extra-page proof-larger-limit proof-unrelated-read proof-stale-selected proof-stale-list proof-slower-refresh proof-slower-withdrawal proof-slower-rename proof-slower-add proof-slower-edit proof-slower-delete proof-missing-reply-pair proof-retired-missing-content proof-retired-stale-content proof-retired-slower-update proof-retired-actions proof-retired-empty-control; do judge control-$c 1 $B $C --correction=selected-agent-current --selected-proof=$P --control=$c $O/$c.json; done; mkdir -p /work/png && (cd /work/sets/twobuild/out && find old-client calibration \( -name "*-baseline.png" -o -name "*-frame-*.png" \) -exec cp --parents {} /work/png \;); bun e2e/acceptance/inbox-thread-native-paint-check.ts --out $O/native-png-equivalence.json /work/png > $O/native-png.out 2>&1; s=$?; echo "JUDGE native-png exit $s want 0"; [ $s -eq 0 ] || rc=1; bun test e2e/__tests__/inbox-thread-parity.test.ts > $O/unit.out 2>&1; s=$?; echo "JUDGE unit exit $s want 0"; [ $s -eq 0 ] || rc=1; bun run test:harness e2e/__tests__/inbox-thread-parity-stages.test.ts > $O/stages.out 2>&1; s=$?; echo "JUDGE stages exit $s want 0"; [ $s -eq 0 ] || rc=1; exit $rc'
```

## Required outcomes

### Job 1, base9: `inbox-thread-parity.e2e.ts`. All 23 rows pass, and each writes one `parity.json` (base records completed results only).
- `<kind>: the first completed stage retains the base's content and actions`, ×10: issue-comment, spec-comment, document-comment, unanchored-document-comment, answered-ask, issue-message, agent, open-ask, approval, decision.
- `<kind>: stored replies, drafts and live updates remain current without a reload`, ×5: issue-comment, unanchored-document-comment, answered-ask, issue-message, agent.
- `<kind>: only visible content completing its dwell is marked read`, ×5: issue-comment, answered-ask, issue-message, agent, open-ask.
- `<kind>: two readers keep focused excerpts in their own view, and a reader who loses the project is answered as the base answers`, ×2: issue-comment, unanchored-document-comment.
- `a stopped turn withdraws exactly its reported messages live; no-answer and non-stopped turns withdraw none`, ×1.

### Job 2, HEAD
- `inbox-thread-parity.e2e.ts`: the same 23 rows pass. The candidate records both open stages: the completed-result mark, then placement settled. A missing or over-bound mark, or placement unsettled at the 30 s bound, is a candidate failure.
- `inbox-document-place.e2e.ts`: all 36 rows pass.
- `inbox-ask-view-moves.multiprocess.e2e.ts` with `INBOX_ASK_MOVES=on`: all 3 rows pass (answered-ask, issue-comment, agent: End, PageDown and wheel).
- The same file with `INBOX_ASK_MOVES=no-view-flush` is the control: all 3 rows must fail, each with a `judgeMove` problem (End short of the thread's end, or deferred content in view). The step must exit non-zero. A row whose thread was fully drawn at input invalidates the control; it does not prove sensitivity.

### Job 3, HEAD against frozen B
**Default run of `inbox-thread-old-client.multiprocess.e2e.ts`, census on.** 28 rows run and all pass. The other 38 skip by their env gates: 25 probe rows and 13 calibration rows.
- `the base client opens <kind> against the candidate server`, ×10 (the 10 kinds above).
- `the candidate client handles the base server's window after <change> of an evicted root`, ×3:
  - withdrawal
  - registry rename (B's 200 with the renamed title, per d5afd6b9; `registry-routing.json` is written)
  - reply
- `selected conversation: frozen oracle, scoped reads and equal-delivery updates`:
  - Refresh, withdrawal and rename each need candidate frame ≤ base frame from the common release (no allowance), with valid two-phase press setup.
  - It writes `retention-<update>-element-timing-census.json`. That census is evidence; no verdict reads it.
  - After 850b09eb, the expected census is no `elementtiming` add or remove in the changed turn on either side.
- `selected conversation: computed stale-selected response is delivered last`, and `… stale-list …`.
- `reply pairs: <kind>: equal-delivery …`, ×12 rows, 34 pairs: add, edit and delete for issue-comment, spec-comment, document-comment, unanchored-document-comment, answered-ask, issue-message, open-ask, approval, decision, decision-reply and retired-decision, plus agent add. Each pair needs candidate frame ≤ base frame.
  - The retired-decision pairs also need the independent retired oracle to match before and after each update.

**Calibration step:** 13 rows pass (`reply pairs: <kind>: identical-build native-paint calibration` ×12, plus `selected conversation: identical-build native-paint calibration`). Each writes `paint-calibration.json`.
- issue-message and agent must now have completed pairs. In 03c8 they had 0, because the harness waited for the wrong event.
- `comparativeProofAvailable` and the frame deltas are an instrument diagnostic, reported per kind, not a product verdict.

### Job 4: every JUDGE line meets its `want`, and the Job exits 0
- `base-self` exit 0 (`--base`).
- `plain` exit 0 (base vs candidate).
- `corrected` exit 0 (`--correction=selected-agent-current --selected-proof=<old-client>`): "PASS: Inbox parity …".
- `expected` exit 0. This writes the base-derived expected candidate. It is control data, never candidate evidence.
- 9 compare controls on the expected candidate, each exit 1 with its named difference: drop-descendant, drop-answer, other-branch, reader-excerpt, own-refresh, missing-action, forbidden-action, mount-read, wrong-read-set.
- 28 correction controls on the candidate plus the paired proof, each exit 1:
  - selected-blank, selected-stale, selected-withdrawn, selected-deleted, selected-access (403), selected-not-found (404), selected-unavailable (503), selected-reader, selected-other-conversation, selected-cross-reader
  - proof-oracle, proof-extra-page, proof-larger-limit, proof-unrelated-read, proof-stale-selected, proof-stale-list, proof-slower-refresh, proof-slower-withdrawal, proof-slower-rename, proof-slower-add, proof-slower-edit, proof-slower-delete, proof-missing-reply-pair
  - proof-retired-missing-content, proof-retired-stale-content, proof-retired-slower-update, proof-retired-actions, proof-retired-empty-control
- `native-png` exit 0: every retained baseline and frame PNG from old-client and calibration decodes, with 0 unavailable. Green and not-green counts are recorded.
- `unit` exit 0 (`inbox-thread-parity.test.ts`, 129 tests at d5afd6b9's harness).
- `stages` exit 0 (`bun run test:harness e2e/__tests__/inbox-thread-parity-stages.test.ts`).

Row lists come from `playwright test --list` on d5afd6b9's e2e in the pod: parity 23, document-place 36, moves 3, old-client 66.
