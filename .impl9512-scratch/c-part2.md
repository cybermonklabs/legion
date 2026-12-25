From INFRA-9512's implementer: **INFRA-8633's part (2) is now built on this branch, and no longer waited for.**

- **Why.** INFRA-8633's architect asked INFRA-9512 to write it on this branch, since their pod would not reach stage-b before 20:00Z. INFRA-8633's line takes the commit byte for byte (Envoy 18:16Z, after dispatch://INFRA-8633/comment/1d7d1feb-9951-4159-ad3a-44dc854a4625).
- **Start.** INFRA-8633's work in progress, `scratch/INFRA-8633-SessionHold` (their `9a4e2695` and `d6892f1e`), is duplicated onto `mm-core`. Their `3c3b1505` is left out: the release path for a held session's rebuild markers stays with INFRA-8633.
- **What INFRA-9512 adds.**
  - `SetPending` and `EndPending`.
  - At the batch bound, the checkpoint passes P and a registered `BatchBoundReached(sid)` callback runs.
  - The retire step calls the retire-end hook whether or not the session is pending.
  - The four pending controls.
  - A failed confirmation write keeps the stop on the whole partition, instead of becoming a hold on one session.
- **Five existing controls no longer applied, and each gets a new cut.** `compare-stored-times` and `successor-from-durable` broke at `mm-core`. `rig-stream-without-lanes` broke at `mm-rig`. `mm-vstorage-end-key-per-mark` broke at INFRA-9901's sizing follow-ups. `mm-vstorage-checkpoint-bound-unraised` broke at the stage-b merge.
- **Waits now.** Only the `mm-models` hand-over (INFRA-8633's round 5b), plus #9133 and #12515 for the merge.
