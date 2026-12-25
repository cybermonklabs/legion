# Brief: block mm-turnon (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first (rules, pod limits, controls form, report), then your block `blocks/mm-turnon.md` whole (plan v65), `blocks/rows-header.md` and `blocks/rows-mm-turnon.md`, `blocks/_global-constraints.md`, `blocks/_decisions.md`, `blocks/_how-confirm.md`, spec v19 (`spec-v19.md`) Decision 3 and the turn-on read, Verification v17 (`verification-v17.md`) `marks-v-production`'s check, and the reports `report-mm-fixtures.md` (the captured Cloud Monitoring, Managed Prometheus, GKE and Kubernetes answers), `report-mm-topology*` (the mark stores' settings and sizing), `report-mm-alerts.md` (the five rules and their render), `report-mm-service.md` (the served series and settings) and `report-mm-vmail.md` (the joined rig and the remote route).

## What is in the tree
- INFRA-9901's check mode is cherry-picked: `packages/envoy/infra/fanoutcmd` (`command.go`, `check_read.go`, `check_read_report.go`, `kubeapi.go`, their tests and `testdata`), with the `fanout` group in `infra/cmd/envoy-infra/main.go`. Your turn-on read extends that package and that group; keep INFRA-9901's code and add beside it.
- `internal/fanout/marksobject` (the marks-on object reader), `topology`'s mark store settings and sizing functions, the alert rules (`alerts/delivery.rules.yaml`, `alertrules`), fan-out's served series (`internal/fanout/service/testdata/served-series.txt`), the listener's mark-family series.
- The joined rig (`internal/fanout/markcheck`, owned by MmVmailC) and `remote-case.sh` (`Production1` runs `^TestMarksVProduction1$`).

## Goal, in order
1. The judge in `packages/envoy/internal/fanout/turnon` (Sources, Read, Judge, Report, `WaitObject`) with its pure tests first and failing (`TestJudgeFailsEachFault`, `TestJudgePassesAnOffStackWithNoOwners`, `TestWaitObjectWaitsForEveryReplica`, and the block's others in that package).
2. The command and adapters in `packages/envoy/infra/fanoutcmd` (the turn-on read's subcommand in the `fanout` group, the committed inputs, the population and owner-serves decoding, the series, policy, owner and deployment readers on the captures), with the block's tests in that module (`GOWORK=off go -C packages/envoy/infra test ...` as the block's fast loop says), including `TestMarksVProduction2Population`, `3`, `4` and `7`.
3. The controls the rows name (`mm-vproduction-*` and the others), each proven against its lowest-level test in the pod and reversed.
4. Last, the rig cases `TestMarksVProduction1`, `2` and `Object` in your own markcheck file (`markcheck/marks_vproduction_live_test.go`), run on the remote route through `remote-case.sh Production1 [scaled]` at a pushed commit of your own worktree (from the latest snapshot on origin's `scratch/INFRA-9512-implementer`; ask your caller for its sha), pushed alone to `refs/heads/scratch/INFRA-9512-turnon` (30-minute timeout). Ask MmVmailC (`write agent://MmVmailC`) for rig changes. **A remote run dies when your session ends**: wait for each run you need before ending your turn, or list it in "Where to resume".

The infra module is outside go.work (`GOWORK=off`); a change to the envoy module that the infra module imports needs the infra module's `go.mod`/replace as the tree already arranges it: read how `fanoutcmd` imports envoy packages today and follow it. Where the block's text and INFRA-9901's code disagree, follow the code and say which line of the block is wrong in your report.

Writable paths: `packages/envoy/internal/fanout/turnon/` (new), `packages/envoy/infra/fanoutcmd/` (add beside INFRA-9901's files; change theirs only where the block asks), `packages/envoy/infra/cmd/envoy-infra/` (the group's table), `markcheck/marks_vproduction_live_test.go`, and the controls your rows name that do not exist yet. Anything else goes to your caller first. No Bazel (your caller runs Gazelle).

Report path: `/legion/scratch/tmp/impl9512/report-mm-turnon.md`, kept current, ending with "Where to resume".
