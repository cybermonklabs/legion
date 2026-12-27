# The two-generation import payloads of INFRA-9633

`reason_802_payload_test.go` writes these files with the real producer, `convertTaskWorkflow`, over
the fixture in `two_generation_fixture_test.go`. They are the input the Dispatch-side close cases
take, because the two sides of INFRA-3570 have no common head: merging `da761f10` (#14262 over
#13801, which holds the import) with `a7ed879e` (#13824, which holds the inclusion evidence and the
verified close) leaves 152 conflicting paths, and `a7ed879e` has no workflow import route at all
(`packages/envoy/internal/dispatch/workflowstore` has no `task_import.go` there). So the payload
crosses between them as a file.

Rewrite the files with:

    LEGION_REASON802_WRITE=1 go test ./internal/daemon/ -run TestTheTwoGenerationImportPayloadsAreTheProducersOwn

## `reason802/` — what the producer writes today

Three variants, one per earlier report commit: `current-head` (the merged pull's own final head
`d093ac43`), `earlier-valid-report` (`8f0ecfb8`, INFRA-9633's recorded shape, an earlier commit of
that pull) and `unmerged` (`1111…1111`, a commit the merged pull does not hold).

**All three files are byte-identical**, and that is the finding. The conversion keeps a run only when
`run.Generation == stage.Generation` or it serves or waits, so generation 3 is dropped and every
variant imports the same thing: generation 4's planner attempt with no report. A close case written
over these payloads cannot tell a delivered earlier report from a truly unmerged one, so it cannot
prove the negative. `TestTheThreeVariantsProduceTheSameImportToday` holds that statement and must
fail once the conversion carries generation 3.

## `reason802-fixed/` — the same producer with a local probe

These were written by the same code with this probe applied in the working tree and reverted
afterwards. It was never pushed, and the branch's `task_workflow_import.go` is unchanged. The probe
is not a proposed fix: its only purpose is to show that the three variants become distinguishable
once generation 3 is carried. The design belongs to that file's owner.

In `convertTaskWorkflow`, the run filter (around line 310 at `da761f10`):

```go
deliveredEarlier := run.Generation < stage.Generation && run.Record.Result == "passed" && run.PRNumber > 0
if run.Starts < 1 || run.Generation != stage.Generation && !serves && !waits && !deliveredEarlier {
        continue
}
```

and the current-attempt assignment (around line 364):

```go
noWorkPlanner := run.Generation == stage.Generation && run.State == "open" && run.Record.Result == "" && run.EndCommit == ""
if owner := owned[task.ID]; (owner == "" || owner == id) && !noWorkPlanner {
```

With it, the three payloads differ, each carrying generation 3's accepted report
`896a18d6-b10d-4456-aec6-076d964832f8` at its variant's commit on theorem-labs/agent-infra#22004,
with generation 4's no-work planner kept as a non-current later attempt whose `previous_attempt`
names the delivered one. No generation-4 work is invented: the planner still has no report, no
commit and no pull request.

## What a Dispatch-side case does with them

| Payload | What the close must answer | Why |
| --- | --- | --- |
| `reason802-fixed/current-head` | closed | the reported commit is the protected pull's final head, so delivery needs no comparison |
| `reason802-fixed/earlier-valid-report` | closed | the final head holds the reported commit, which `workflow_merge_inclusions` records through `askMergeInclusion` (#13824) |
| `reason802-fixed/unmerged` | refused, `CLOSE_DELIVERY_MISSING` | the final head does not hold the reported commit |
| any of `reason802/` | refused, `CLOSE_DELIVERY_MISSING` | generation 4's planner slot is undelivered and generation 3 is absent |
