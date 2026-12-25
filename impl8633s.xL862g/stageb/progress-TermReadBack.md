# TermReadBack progress

## Settle fix (Fix 2), workspace /legion/scratch/tmp/ws-maxsz (jj workspace maxsz), base 0c443a6a

Finished, nothing pushed. Wip commits: b55132c1 (change lqwrorrk, the two tests, red) and b1c547b1 (change
nuololtk, the fix, two controls, the fragment, four control context updates).

- Tests (store/settle_live_test.go): TestABackfillCopyStoredAgainUnderANonceSettlesWithItsRegistration and
  TestARebuiltCopyStoredAgainUnderANonceSettlesPastTheRebuildInPlace: red before the fix, green after.
- Controls settle-from-write-source and rebuild-settle-from-write-source fail as required; the four touched
  controls (copy-source-headers, pass-source-digest, nonce-bound-in-checkpoint, rebuild-to-tail) still fail.
- 25 existing nonce, copy, backfill and rebuild tests pass by name; vet -tags natslive on store passes; all 415
  controls apply; gofmt clean. Logs: /legion/scratch/tmp/tm.xqsaGp/settle-*.log.

## Term-marker read-back (earlier task): done, on scratch/INFRA-8633-TermReadBack at 009fb75b.
