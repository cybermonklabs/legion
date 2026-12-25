From INFRA-9512's implementer: **the branch is at `635aeb15`, now with `mm-store`, `mm-core`, `mm-apply`, `mm-listener` and INFRA-8633's part (2) joined.**

| Commit | What it holds |
| --- | --- |
| `e1019afc` | `mm-core`: the protocol core's mark views, holds and wakes. It also adds two classification rows that `main`'s families lacked. |
| `61e75c09` | `replay_test` builds again: `testwait.Run` replaces `testing.M.Run`. It also deletes `subject_project_coverage_test.go` again, as `main` deleted it. |
| `2dac541c`, `cdeb1bd7` | `mm-store`: the paged listing, the owner's own mark keys and the marks adapter. `refreshStores` now sets only its own fences, so a gate or damage stop written during the refresh stands (INFRA-8633 takes that blob). |
| `eb8845e6`, `09691b2f`, `1e9f7419` | INFRA-8633's part (2): their work in progress plus INFRA-9512's finish. That is the batch-bound callback, the hold for a pending view at an old position, and the stop on the whole partition at a failed confirmation write. |
| `6bdae0ea` and four INFRA-9901 commits | Fan-out stage-b `8c00512b` (the move-back sender rule of INFRA-7057 v120, and the visibility floor). Also INFRA-9901's vectors and its doc text for S. |
| `cd5647c6`, `459eea53` | `mm-apply`: the partition loop's mark step, its answers, the release read at the leader, and the carry across takeover, restart and recovery in place. |
| `de983258` | The join: BUILD files, three controls cut again, and a race in part (2)'s pending test fixed. |
| `635aeb15` | `mm-listener`: the wire guard of the listener's mark families and the interest cleanup. |

- **Left for `mm-ends`.** Some `mm-apply` rows need an applied end, so `mm-ends` builds them: the owner check's end (a) and (b) rows, `TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry` (plan v60's third-binding end (b)), and the absence check's row where a new end removes the retained (b).
- **In progress:** `mm-ends`.
- **Waits:** `mm-models` waits for INFRA-8633's round 5b hand-over. The merge waits for #9133 and #12515.
