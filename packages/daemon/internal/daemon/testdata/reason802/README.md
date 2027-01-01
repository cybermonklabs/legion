# The two-generation import payloads of INFRA-9633

`reason_802_payload_test.go` writes these files with the real producer, `convertTaskWorkflow`, over
the fixture in `two_generation_fixture_test.go`. They are the input the Dispatch-side close cases
take, because the two sides of INFRA-3570 have no common head: merging `da761f10` (#14262 over
#13801, which holds the import) with `a7ed879e` (#13824, which holds the inclusion evidence and the
verified close) leaves 152 conflicting paths, and `a7ed879e` has no workflow import route at all
(its `packages/envoy/internal/dispatch/workflowstore` has no `task_import.go`). So the payload
crosses between them as a file.

Rewrite the files with:

    LEGION_REASON802_WRITE=1 go test $(../envoy/scripts/nats-server-stamp.sh) ./internal/daemon/ -run TestTheTwoGenerationImportPayloadsAreTheProducersOwn

`LEGION_REASON802_DIR` names another output directory.

Three variants, one per commit generation 3 reported: `current-head` (the merged pull's own final
head `d093ac43`), `earlier-valid-report` (`8f0ecfb8`, INFRA-9633's recorded shape, an earlier commit
of that pull) and `unmerged` (`1111…1111`, a commit the merged pull does not hold).

## `reason802/` — what this branch's producer writes

**All three files are byte-identical**, and that is the finding. The conversion keeps a run only when
`run.Generation == stage.Generation` or it serves or waits, so generation 3 is dropped and every
variant imports the same thing: generation 4's planner attempt with no report. A close case written
over these payloads cannot tell a delivered earlier report from a truly unmerged one, so it cannot
prove the negative. `TestTheThreeVariantsProduceTheSameImportToday` holds that statement and fails
once the conversion carries generation 3.

## `reason802-converted/` — the same producer with OutsideContinuation-2's converter

These were written by the same test with OutsideContinuation-2's converter patch applied in a
throwaway checkout of this branch's commit `4353ab17fa90515cd1c8c244d998642e331dad10` and never
pushed here. The converter change is that lane's to land; this branch's
`packages/daemon/internal/daemon/task_workflow_import.go` is unchanged.

- Patch: `gs://<build-results-bucket>/results/INFRA-3570/reason-802-converter-820a8556/convert.patch`,
  SHA-256 `59f92eb0799c89dc665fcce6abb0a1d90a03f3c51a621248219ca2e2bea1c059`, verified before applying.
- Resulting tree: `820a85560b4a8a50a339fb896e201dc208e0befe`, confirmed with `git write-tree`.
- With it, `TestTheTwoGenerationImportKeepsTheDeliveredEarlierReport` and
  `TestTheTwoGenerationImportCarriesNoGenerationFourWork` both pass, and the three payloads differ.

Each carries generation 3's accepted report `896a18d6-b10d-4456-aec6-076d964832f8` at its variant's
commit on theorem-labs/agent-infra#22004, and keeps generation 4's planner with no report, no commit
and no pull request. No generation-4 work is invented.

## What a Dispatch-side case does with them, and the obstacle that remains

| Payload | What the close must answer | Why |
| --- | --- | --- |
| `reason802-converted/current-head` | closed | the reported commit is the protected pull's final head, so delivery needs no comparison |
| `reason802-converted/earlier-valid-report` | closed | the final head holds the reported commit, which `askMergeInclusion` records in `workflow_merge_inclusions` (#13824) |
| `reason802-converted/unmerged` | refused, `CLOSE_DELIVERY_MISSING` | the final head does not hold the reported commit |
| any of `reason802/` | refused, `CLOSE_DELIVERY_MISSING` | generation 4's planner slot is undelivered and generation 3 is absent |

**The converted payloads do not yet reach those answers, and the reason is in the payload itself.**
Generation 4's planner is imported with `"current": true` and generation 3's delivered attempt with
`"current": false`. Dispatch's close reads the slot's current attempt first
(`TaskResultAttempt`, `packages/envoy/internal/dispatch/workflowstore/task_snapshot.go:304-313` @
`a7ed879e`), so it sees the undelivered planner and refuses every variant alike; and cancelling the
planner's slot instead makes `undeliveredPlannedMerges` skip it, after which the close rests on the
protected merge alone and **closes** every variant alike. Either way the three do not discriminate.

So the paired protected close needs generation 3's delivered attempt to be the slot's result while
generation 4's no-work planner ends — `workflow_task_slots.result_attempt`, which the import never
sets (`packages/envoy/internal/dispatch/workflowstore/task_import.go` writes `attempt` only, for a
`current` attempt). That is this lane's remaining work, and it is what the close cases wait on.
