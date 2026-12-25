# Brief: adapt our code to INFRA-9901's round-1 records (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first (rules, comment rule, pod limits, report). The shared tree's history now carries INFRA-9901's round 1 (cherry-picked: `ade3a6699c` the records change, under it three test-only commits), per INFRA-9901's architect's rulings (`rules-9901-a22881c2.md` here). What changed for our code (INFRA-9901's implementer):
- `held.<sid>` is an empty marker: `Held` is empty, `EncodeHeld` writes zero bytes, `HeldMaxBytes` is 0; the decoder accepts only the zero-byte value.
- `MarkSource.Host/Title` and `MarkRecord.Host/Title` are `*string`, nil where absent (an empty string is valid and round-trips).
- `MarkSubject`'s error carries `ParseMarkSubject`'s reason.
- The re-store wake's id includes P beside the interval's index (the vector in `packages/contracts/fixtures/envoy-native/marks.json` carries P): our id builder follows the vector.
- New: `native.DecodeFanoutIdentityRecord` / `EncodeFanoutIdentityRecord` (`FanoutIdentityRecordMaxBytes` 165; `MarksStreamID` "" = absent). MmRules20 uses these for Q2; do not write the Q2 logic, only keep any existing fanout-identity reader/writer compiling on the new type if it must change (tell MmRules20 what you changed).

## The work
1. Make every package of ours that uses these compile and keep its behaviour: `internal/fanout/...` (marks, store, scan, service, fanouttest, markcheck, turnon), `internal/nativeaccounts`, anything `go vet -tags natslive ./internal/fanout/... ./internal/nativeaccounts/... ./listenerwire/...` names. Where our code read `held_at` (the held hour alert's age, the held-sessions series, any age of a `held.<sid>`), take the KV message's stored time instead (the key's stored message timestamp from the store's read), test first where a test covers that age (the held hour row must still fire at its hour, measured from the key's stored time).
2. Where our code builds the re-store wake id, add P as the vector says; the wake-id test against the vector must pass (and `mm-vowner-wake-id-unkeyed.patch` and any control on the id builder must still apply and fail: re-cut if the lines moved, headers unchanged).
3. Host/Title: our core and rig read them; nil where absent; keep each test's assertions true to the contract (absent vs empty).
4. Vet each touched package once through `/legion/scratch/tmp/impl9512/podgo.sh` (one slot), and run by name the tests of each changed function (wake ids, held age, record host/title, the store's held marker write/read).

Other workers edit the same tree (MmRules20 in marks/store/scan for Q1/Q2; VCopyA in marksobject and service/marks.go; VCopyC in scan/marks_wakes.go and marks_apply.go for CR49; RemoteTriage in scan tests; markcheck case files by many). Tell the owner (`write agent://<name>`) before you edit a file they hold, and keep each edit minimal: only what the API change forces. Report: `/legion/scratch/tmp/impl9512/report-mm-records9901.md`: each file changed and why, the vet and test output, ending with "Where to resume". Message me for decisions.
