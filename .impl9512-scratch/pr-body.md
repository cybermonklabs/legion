Chain: stacked on `legion/INFRA-8633.stage-b` (INFRA-8633's fan-out line, which its pull request merges), merged at `5043396cb262312ef63c16edb6d96418e61641e3` in `9ce5ccdd`, over the merge of `main` at `a1e28d8b` (`18ccf23c`) and the base merge of INFRA-8633's line with #12515 and #9133. The branch cherry-picks INFRA-9901's commits (the native mark records, the mark stores' sizing, `--check-read`, the alert rules' owner annotation, a held change with no store), each recorded on INFRA-9512. It retargets to `main` once INFRA-8633 merges, and merges after INFRA-8633's pull request, INFRA-9901's, #9133 and #12515.

This draft is a work in progress: the verification blocks (the joined rig's cases), the turn-on read's block and the models are not in it yet.

**Outcome:** while its owner has marked a suspended agent's session, fan-out keeps that session's contexts registered past the absence bound, copies its mail, wakes its owner while a copy waits, ends the mark in R18's four ways and keeps it through restarts, takeovers and a restore of either mark store; `ENVOY_FANOUT_MARKS` stays off until a stack's turn-on read passes.

**Why:** R18 of INFRA-6725: a suspended agent's mail must still be there when it wakes. This is fan-out's and catch-up's part (INFRA-9512, spec v17, Verification v15, with the newer versions INFRA-7180 approved in the person's place).

**Change (so far):**
- With `ENVOY_FANOUT_MARKS=on`, each partition applies an owner's mark at its position, answers it once every copy below it is stored, and holds the session's contexts from absence retirement until the mark ends by its owner's end, a newer binding's end, its contexts' own retirement or the move back.
- While a copy below the mark waits unhandled, fan-out stores the owner a wake on its lane, again each re-wake interval.
- A new identity of `envoy_session_marks` or `envoy_session_ends` shuts the owner key's gate until the reconcile writes back what the restore lost and settles every session; the checkpoint carries the ends frontier while a hold defers an end check.
- Fan-out serves nine mark series, and the alert rules file gains five rules owned by `marks`, each with a runbook.
- The listener keeps the mark's two subject families private on the wire.

**Proven by:** each block's tests run by name in the issue pod (natslive, `-parallel 1`), each failing first, and each named control under `internal/fanout/controls/` applied, seen failing its test and reversed; the reports and their lines are recorded on INFRA-9512. On the remote route at `9ce5ccdd`: `nativeaccounts_test`, `topology_test`, `topology_natslive_test` and `fanouttest_test` pass; the split alert targets pass alone in 11.6 s to 23.4 s. The joined rig's case `TestMarksVMail2` passes scaled and record.

**Not proven:**
- The joined rig's cases of `marks-v-mail`, `marks-v-storage`, `marks-v-owner`, `marks-v-record`, `marks-v-copy`, `marks-v-long-stop` and `marks-v-production`, and the models.
- `scan_test` and `service_test` on the remote route at this head: at `9ce5ccdd` they failed on INFRA-8633's own tests (main's 60 s case cap, a 535 s drain test and a flaky containment test, each also failing at INFRA-8633's stage-b head), which INFRA-8633 fixes.
- The testnats natslive target under Docker: the remote route has no Docker, so only this pull request's CI runs it.
- That each intermediate commit builds alone: the commits are layered for review, and only the head is vetted and tested.

## Contract change census
- `listenerwire.FanoutOwner.Gate` and `FanoutCheckpoint.EndsFrontierAt` (codec version 3, `FanoutOwnerMaxBytes` 857, `FanoutCheckpointMaxBytes` 1832): written and read only by fan-out; generated from `packages/contracts/src/envoy-fanout.ts` with shared vectors. A release before this one keeps the fields it does not know through INFRA-8633's keep-unknown checkpoint (`TestACheckpointKeepsTheFieldsThisReleaseDoesNotKnowThroughItsOwnersCommits`). Search: `git grep -n 'FanoutOwner\b\|FanoutCheckpoint\b'` over `packages/`.
- `internal/fanout/service/testdata/served-series.txt`: read by `alerts/check/rules_test.go`; #13244 (INFRA-8516) changes that reader to sample lines, and the merge of `main` that brings it keeps both.
- `alertrules.Values` gains the key `alertrules.For`: read by INFRA-9520's policy build, told on INFRA-9520.
- The settings `ENVOY_FANOUT_MARKS` (now takes `on`), `ENVOY_MARKS_ON_OBJECT`, `ENVOY_FANOUT_OWNER_LANES`: read by `cmd/fanout` alone; off by default.
- `testnats.LoadedHubImage`, the testnats teardown and f-joined's catch-up rows in `nativeaccounts`/`fanouttest`: taken byte for byte by INFRA-8633's and INFRA-8632's lines, as their architects agreed.
