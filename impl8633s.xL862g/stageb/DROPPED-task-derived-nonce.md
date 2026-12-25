# The derived nonce: HMAC(secret_p, copy id, k) in place of stored nonce keys

Do not start until the parent sends spec v100's number. The architect decided this at Envoy 2026-12-24 18:56Z, and the spec carries it as v100.

Read /legion/scratch/tmp/impl8633s.xL862g/stageb/context.md whole first. Its rules bind you: the comment rule, no time.Sleep, tests well inside 60 s, the build lock, pushes in the background without `--allow-new`, and the report form. The pod has 2 CPUs: run one Go command at a time under the lock.

## Why

The nonce term counts Batch × C live nonce keys and M × Batch × C purge markers per partition. At P = 256 that is about 151M subjects and about 48 GB of nats-server's subject index per server, above the 32 GiB servers. A derived nonce removes the keys, the markers, the term, the deadlock question and the commitLocked purge defect.

## The rule (spec v100's R5 duplicate rule)

- **Derivation.** N_k = HMAC-SHA256(secret_p, copy id, k). k starts at 0 and moves to k+1 only after a confirmed foreign duplicate at k: the duplicate's read finds a message on another subject, or one that `ours` rejects (store/copy.go:440-456). An unconfirmed duplicate, where the read fails, stays at k, as today. No nonce state is stored.
- **The secret.** There is one per partition, in its own key of envoy_fanout, `secret.<partition>`: 32 random bytes from crypto/rand.
  - The first acquisition writes it in the acquisition batch, expecting the subject empty, through bus.CreateIfAbsent.
  - Every owner reads it at the stream's leader at activation (readLast), never from the takeover snapshot: the snapshot reads only up to the checkpoint's sequence (witness.go:314).
  - A lost secret is written again as a lost owner key is (contender.go:398-403).
  - Its value is the named type `listenerwire.FanoutSecret` (the architect, Envoy 19:08Z), under Decision 2's one codec rule: the contract in packages/contracts/src/envoy-fanout.ts as `{"secret":"<64 hex>"}`, its codec, a round-trip vector, a size test at its maximum, and a FanoutPersistedKinds entry. Its stored record is rB = 34 + 27 + 284 + 77 = 422 B.
- **Order of tries.** A new owner tries the raw id first, then N_0, N_1 and so on.

## Delete

All of it, with paths and lines as NonceBound found them at stage-b. Re-check each at your head.

- **Contract:**
  - packages/contracts/src/envoy-fanout.ts :159, 174, 557-574, 789, 854-857, 905. Keep the random_id kind: FanoutContextState's change field uses it.
  - Then gen:go, giving listenerwire/fanout_generated.go (:122, 335-354, 488, 492, 555-558).
  - listenerwire/testdata/fanout/FanoutNonce.json.
  - listenerwire/fanout_live_test.go :71, 351-363.
- **Store:**
  - nonce.go, the whole file.
  - copy.go:390-398, rewritten for the derived nonce.
  - owner.go :70-79, 131, 143, 446-452, 499-517.
  - contender.go :500-503, 524-527, 547.
  - takeover_state.go :40, 129-142.
  - witness.go :294-295.
  - The docs in store.go :52-55, 144.
  - Keep batch.go's purgeTTL branch: wake keys use it (owner.go:423, wakeMarkerTTL).
- **Scan:** partition.go:747-748; scan.go:42-48 (doc), 356-359, 371-373; scan_live_test.go:1326-1331.
- **Topology:**
  - The nonce and purge-marker terms in fixed_infra-8633.go (:20-26 doc, 41, 53-57 doc, 177-185, 266-268, 293-297) and their tests (fixed_infra-8633_test.go :59, 68, 91; fixed_infra-8633_live_test.go :150-161, 165-184).
  - fanout_state_header.go :23-24 (the nonce key and purge marker in the list of batch-enders).
  - AllowMsgTTL stays: wake keys' purge markers use it.
  - The rows (legion/INFRA-8633.storage-rows) lose the nonce terms. That is a separate commit on that line; the parent arranges it.
- **Tests to delete:**
  - acquire_live_test.go:545;
  - actual_witness_faults_live_test.go:60;
  - ids_live_test.go :543, 614;
  - nonce_fence_live_test.go:17;
  - the nonce subtests in guard_live_test.go:153-175;
  - stored_headers_live_test.go:401-405;
  - the nonceKeys helper (writer_rig_live_test.go:40).
- **Tests to rewrite**, keeping the behaviour and dropping the key checks:
  - deposed_live_test.go:80-83;
  - duplicate_get_live_test.go:42-45;
  - ids_live_test.go :383-386, 425, 454-509;
  - predecessor_live_test.go :284, 318-321;
  - fanouttest/requests.go :287, 447-449, 653-657;
  - fanouttest/loss.go:694-696.
- **Controls:**
  - Delete nonce-bound-in-checkpoint, nonce-create-over-marker-at-zero, nonce-marker-no-ttl, nonce-purged-at-settle and unfenced-nonce-create.
  - Rewrite successor-replaces-copy-nonce and unconfirmed-raw-id-never-republished to the derived form.
  - Rebase the controls whose context names nonce keys so that each still applies and plants its fault: commit-stops-on-any-failure, reread-stops-at-once, create-without-guard, one-not-found-is-absence, pull-above-checkpoint, router-reads-partition-contexts, damaged-holder-copies, no-retention-after-owner-key, duplicate-is-stored, no-message-is-foreign and unconfirmed-duplicate-is-stored.

## Tests

Write them first and see them fail:
- TestThreeHundredForeignDuplicatesOfOneSourceSettleAcrossATakeover (ids_live_test.go:771) must still pass without its key counts (:802-805, 832-841, 848-850).
- A planted raw id and N_0 together: the copy settles under N_1.
- A secret created after the last checkpoint is found by the next owner.
- A restore that loses the secret: the next owner writes a new one and copies again, as a lost owner key.

New controls, each failing its test by its own command:
- a build that keeps k fixed after a confirmed foreign duplicate, where a planted raw id and N_0 together must stall it;
- a build that reads the secret from the takeover snapshot, so a secret created after the last checkpoint goes missing;
- a build that derives without the secret.

## Report

Each command with its outcome, each new test's measured time, every path changed or deleted, and your wip commit ids. Do not push; the parent pushes.
