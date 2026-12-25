# Brief: block mm-vstorage, second worker (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first, then `brief-mm-vstorage.md` (the first worker's brief: block, sources, route) and `report-mm-vstorage.md` whole, ending with "Where to resume": it holds the design of the five case tests, the lower-level tests and the controls' state (every `controls/mm-vstorage-*.patch` already exists).

## What changed since that report
- The pod was replaced; nothing of yours was lost (you had built nothing).
- `remote-case.sh` now takes `<check><case>`: `StorageRepair` runs `^TestMarksVStorageRepair$`. The `--sh` line is `"$LEGION_REMOTE_TEST" --ref <sha> --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh StorageRepair [scaled]'`.
- MmVmailC owns markcheck's rig (`rig.go`, `catchup.go`, `scaled.go`); it is adding a rig option to set `envoy_session_ends`' byte limit for your `EndsFull` case and will tell you. Ask it (`write agent://MmVmailC`) for any other rig change.
- A fresh snapshot of the shared tree is on origin's `scratch/INFRA-9512-implementer` (ask your caller for its sha); your worktree under `$TMPDIR` at it, your files copied in, committed, pushed only to `refs/heads/scratch/INFRA-9512-vstorage` (30-minute timeout).

## Goal
Build the design: `markcheck/marks_vstorage_live_test.go` with the five case tests (`TestMarksVStorageFanoutKeysHaveForms`, `PagedListing`, `EndsFull`, `Restore`, `Repair`, or the names the block gives), each following the Verification's words, the left-out clauses excepted (their issue in your report). Run each lower-level test in the pod by name, each case on the remote route through the script (scaled first, then record), and each control against its case at a control commit. `TestMarksVStorageRepair`'s scaled run time goes in the report (the handoff note needs it). The checkpoint clauses are mm-wire's tests and controls: list them for the check result, run nothing new.

## Rules beyond the common brief
- Write only `markcheck/marks_vstorage_live_test.go` and helpers of your own there; anything else goes to your caller first.
- **A remote run dies when your session ends.** Wait for each run you need (`wait`) before ending your turn, or write in "Where to resume" exactly which run to start again.
- Keep the report current after each result; the pod may be replaced again.

Report path: `/legion/scratch/tmp/impl9512/report-mm-vstorage.md` (append a "Second worker (MmVstorageB)" section, ending with "Where to resume").
