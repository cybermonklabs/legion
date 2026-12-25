# Report: adapt INFRA-9512's code to INFRA-9901's round-1 records (MmRecords9901)

Status: every edit is in place and compiles where the tree builds; the store and scan test runs are not done, because other workers' changes to `topology` and `internal/nativeaccounts` are only partly in the shared tree, so `internal/fanout/store` does not build right now. The steps left are under "Where to resume".

## Decisions
- C25 (store/lastseqfault_marks_test.go, odatrace): asked Main. Main first said (a), then reversed after the architect objected, asking whether the harness can judge by sequence or stored time. Finding sent: it cannot without INFRA-7052's files (`Contender.Owns` takes only the stored bytes; `Rig.stored` drops `m.Seq`; `lost()` judges those names; `Read`/`Effects` judge nothing; `Skipped` is "skipped"). Architect's decision (1), relayed by Main: C25's five planted trials expect no harm, with the reason in the row, and the file's opening line names C25 as the exception. **Changed expectation**: C25 planted-success ×4 and transient planted-no-gate now `Expect{None: …}`; Envoy's and the faulted-read trials keep their default.

## Findings
- No code of ours reads `held_at`, nor any age or sequence of held.<sid> but the owner's delete (which reads the sequence again at the leader). `store.Marks.CreateHeld` was the only writer of `held_at`; nothing decoded a held.<sid> value. `envoy_marks_held_sessions` counts envoy_fanout's markheld.<sid> keys and pending views (service/marks_series.go:35, scan/marks_restore.go:1164); the held alert's hour is its `for: 1h`. So no age moved to the KV stored time, and the held hour row is untouched.
- Re-store id: `RewakeID(key, sid, lane, p, i)` and `WakeID(key, sid, lane, p, uint64(i))` now build the same LaneMsgID inputs (both `marked_mail`, session, lane, P, one number), so a re-wake of interval i and a copy wake whose lowest record is i share an id. That follows the vector as INFRA-9901 wrote it; it is the contract's question, not changed here.
- fanout-identity: nothing changed; our writer/reader still use `EncodeIdentityRecord`/`DecodeIdentityRecord`, which compile and round-trip. Told MmRules20.
- Control `mm-wakes-takes-project-wake.patch` no longer applies: its second hunk's context `key := l.answerKey(p.running)` is gone from scan/marks_wakes.go since VCopyC's CR49 change (`key, ok := l.wakeIDKey(p.running)`). Not a line I changed; VCopyC's or Main's to re-cut.

## Files changed
- `internal/fanout/marks/ids.go`: `RewakeID(key, sid, lane, p, interval)`: P among the inputs, per the vector; doc names P.
- `internal/fanout/marks/ids_test.go`: the re-store row takes 4 inputs (P); the new vector "the same re-store under another P" is checked (differs from the first P's id).
- `internal/fanout/marks/helpers_test.go`: `Host`/`Title` as `new("…")`.
- `internal/fanout/scan/marks_wakes.go` (VCopyC's file, their go-ahead): `StoreMarkWake`'s re-wake id passes `w.Source.Seq` (P).
- `internal/fanout/store/marks.go`: `CreateHeld` writes `native.EncodeHeld(native.Held{})`, the empty marker; doc says so.
- `internal/fanout/store/marks_live_test.go`: new `TestCreateHeldStoresTheEmptyMarker`; `older.Title = new(…)`.
- `internal/fanout/store/owner_marks_live_test.go`: `Host`/`Title` pointers.
- `internal/fanout/store/ids_live_test.go`: the re-wake row's id passes `wake.Source.Seq`.
- `internal/fanout/store/lastseqfault_marks_test.go`: C25's values `EncodeHeld(Held{})`; its five planted trials `None` with the architect's reason; the file's opening line names C25 as the exception.
- `internal/fanout/scan/marks_wakes_live_test.go`: `rewakeID` helper (P 1, the planted record's) used by the two re-wake tests.
- `internal/fanout/scan/marks_restore_held_live_test.go`, `marks_stats_live_test.go`, `marks_zero_gen_live_test.go`, `marks_zero_neveron_live_test.go`: `EncodeHeld(native.Held{})`.
- `internal/fanout/scan/marks_restore_full_live_test.go`: `rec.Title = new(…)`.
- `internal/fanout/markcheck/copyrules.go`: `MarkTitled` sends `Title: &title`.
- `internal/fanout/markcheck/marks_vcopy15a_live_test.go`: titles as pointers, compared by value; the 256-byte title check reads the pointer (-1 for none); `craPutHeld` writes the empty marker.
- `internal/fanout/markcheck/marks_vrecord_live_test.go`: `vrMark` sends `&host`, `&title`; Record3 compares by value (`reflect.DeepEqual`, absent ≠ empty) and names an absent field `absent` (`vrText`).
- `internal/fanout/markcheck/marks_vstorage_live_test.go`: the repair check compares Host/Title by value (`reflect.DeepEqual`); a pointer `!=` would compare addresses.
- `internal/fanout/markcheck/marks_vowner_ids_live_test.go`: the vector check routes the re-store rows (by name) to `RewakeID` with P and requires a re-store row; Owner11 plants and awaits the re-wake id under the stopped session's P (its record's `Source.Seq`).
- `internal/fanout/turnon/judge_test.go`: the "values at the terms" row counts fanout-identity at `FanoutIdentityRecordMaxBytes` (MmTurnon's go-ahead).
- Controls re-cut, headers unchanged: `mm-vowner-wake-id-unkeyed.patch`, `mm-vcopy-cr50-lapse-copy-id.patch`, `mm-vcopy-cr50-lapse-stored-as-copy.patch`.

## Tests run so far
- `TestWakeIDsAreKeyedAndStable` RED (RewakeID taking P but not using it): `ids_test.go:104: RewakeID of "a re-store: …" = …6160a0ae…, want …7134214b…` and `ids_test.go:108: RewakeID of "the same re-store under another P" = …6160a0ae…, want …1b3d1309…`. GREEN after P added: `--- PASS: TestWakeIDsAreKeyedAndStable (0.00s)`, `ok … 0.028s`.
- gofmt -l on every changed Go file: clean (after one alignment fix in the C25 map).
- Wake-id collision (architect's ruling via Main; INFRA-9901 takes the fix in part A: id word `marked_mail_rewake`, prefix `envoy-fanout:marked_mail_rewake:`, HMAC over ["marked_mail_rewake", session, lane, P, interval]): new `TestARestoreAndACopyWakeOfOneIndexGetDifferentIDs` (marks/ids_test.go), reading the fixture's re-store vector's key and inputs. RED now, as it must be until the cherry-pick, since `RewakeID` stays kind-free and no builder of ours duplicates INFRA-9901's: `ids_test.go:92: the re-store in interval 20446 and the copy wake of lowest record 20446 share the id envoy-fanout:marked_mail:7134214b…` and `ids_test.go:95: RewakeID = envoy-fanout:marked_mail:7134214b…, want envoy-fanout:marked_mail_rewake:a69170a5…`. The fixture's re-store vector id is itself the copy wake id of lowest record 20446: the collision is in the vector too.
- `TestCreateHeldStoresTheEmptyMarker` RED (overlay `red.json`: `CreateHeld` writing the old `{"held_at":…}` value): `--- FAIL: TestCreateHeldStoresTheEmptyMarker (13.66s)`, `marks_live_test.go:510: held.ses_mark_held_empty holds "{\"held_at\":\"2026-12-25T15:06:36Z\"}", which DecodeHeld refuses: native: held key: not the empty marker`. This is also the wrong-input run: the old value is refused.

## Controls
- `git apply --check` passes for the three re-cut controls and for every other control on ids.go, marks_wakes.go (but mm-wakes-takes-project-wake, above) and store/marks.go.
- Each control is proved by `go test -overlay` with the file the patch gives (scratch copies under `/legion/scratch/tmp/tmp.JFK9IdNLI1/`, made from the tree file plus the patch's change; the patch is `diff -u` of the two), so the shared tree, which other workers build, is never left patched.
- mm-vowner-wake-id-unkeyed: `--- FAIL: TestWakeIDsAreKeyedAndStable (0.07s)`, first line `ids_test.go:90: WakeID of "a first wake: …" = …8a16dab8…, want …e31b8a4d…`; also `ids_test.go:104` (RewakeID of "a re-store: …" = …59574bb2…, want …7134214b…) and `ids_test.go:175: RewakeID gives … under another key too`.
- mm-vcopy-cr50-lapse-copy-id: `--- FAIL: TestWakeIDsAreKeyedAndStable (0.04s)`, first line `ids_test.go:99: LapseWakeID of "a presence-lapse wake: …" = …e31b8a4d…, want …7bedb8a6…`; also `ids_test.go:183: a lapse wake at the copy wake's lowest record shares its id …` and `ids_test.go:186: lapse wakes after two presence puts share an id`.

## Vet
- `podgo.sh go -C packages/envoy vet -tags natslive ./internal/fanout/... ./internal/nativeaccounts/... ./listenerwire/...` (before the slot rule changed): only error `internal/fanout/markcheck/marks_vcopy15b_live_test.go:1165:66: not enough arguments in call to marks.RewakeID` (a call VCopyC's CR49 test added after my first grep); every other package vetted clean.
- After fixing that call (P = the record's `Source.Seq`): `podgo.sh go -C packages/envoy vet -tags natslive ./internal/fanout/markcheck/` → `vet markcheck exit 0`.

## Other results
- `go test -parallel 1 -count=1 -run '^TestJudgeFailsEachFault$' ./internal/fanout/turnon/` → `ok … 0.896s`.
- `go test -parallel 1 -count=1 ./internal/fanout/marks/` → `TestWakeIDsAreKeyedAndStable` passes; `TestTheReconcileDecisionTable` fails 5 rows wanting `Landed` that `Reconcile` never sets: another worker's in-progress `reconcile.go`/`reconcile_test.go` (the `Landed` field and its rows are in the working copy's diff, not mine).
- Store RED run blocked twice by other workers' half-landed changes, not by mine: first `internal/nativeaccounts/nativeaccounts.go:47:27: undefined: topology.FanoutAccount`, then `topology/fixed_infra-9512.go:99:107: undefined: MarkStoreRequestInfoBytes` (MmVowner's sizing change to topology/nativeaccounts).
- Also changed after the first draft of this list: `internal/fanout/markcheck/marks_vcopy15b_live_test.go:1165`: the CR49 check's re-wake id passes the record's `Source.Seq` (P).
- Not run in the pod, remote-only by their own script: `TestMarksVOwner11` (`markcheck/remote-case.sh Owner11`) and `TestMarksVRecord3` (`markcheck/remote-case.sh Record3`); the C25 slices need the hooked nats-server (CI's `lastseqfault_marks_c25_*` targets).

## Where to resume
Each item is one podgo call, one named test, from `packages/envoy`, once `go vet -tags natslive ./internal/fanout/store/` builds again (topology's `MarkStoreRequestInfoBytes` lands). Scratch: `/legion/scratch/tmp/tmp.JFK9IdNLI1/`. Before step 1, refresh `red_marks.go`: copy the tree's `store/marks.go` and put the old `held_at` line in `CreateHeld`.
1. RED: `go test -overlay /legion/scratch/tmp/tmp.JFK9IdNLI1/red.json -tags natslive -parallel 1 -count=1 -timeout 300s -run '^TestCreateHeldStoresTheEmptyMarker$' ./internal/fanout/store/`. The test must fail at `DecodeHeld refuses`.
2. GREEN: the same command with no overlay.
3. C25 expectations, with the stub harness from the overlay: `go test -overlay /legion/scratch/tmp/tmp.JFK9IdNLI1/lsf.json -tags natslive -parallel 1 -count=1 -v -run '^TestLastSeqFaultC25$' ./internal/fanout/store/`. Before running it, refresh `lsf/lastseqfault_marks_test.go` from the tree, with line 1 changed to `//go:build natslive`.
4. `-run '^TestEveryFanoutWriteKindHasItsIdFormAndCondition$/^(re-wake|held_key)$'` (store, natslive).
5. Scan, natslive: `TestTheWakeIsStoredAgainEachInterval`, then `TestRepeatedWakesMergeInTheDuplicateWindow`, then `TestTheWakeIsStoredOnTheCopysStore`. Then the stored-as-copy control: the same test with `-overlay /legion/scratch/tmp/tmp.JFK9IdNLI1/stored.json`, which must fail. If VCopyC has changed `scan/marks_wakes.go`, refresh `wakes/stored.go` first.
6. Vet each touched package once: `./internal/fanout/store/`, `./internal/fanout/scan/`, `./internal/fanout/marks/`, `./internal/fanout/turnon/` (`-tags natslive`). markcheck is already clean.
7. Ask VCopyC or Main to re-cut `mm-wakes-takes-project-wake.patch`. Its CR49 context moved, and it is not mine.
