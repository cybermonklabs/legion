**Outcome:** each run of the `merge-window` check is stored with its App's id, also where Dispatch's configuration has the App's client id alone.

**Why:** INFRA-10507. #20257 stores the App's id with each run, as the other checks do. Two cases were left open there. Where the configuration has the client id alone, a run got no id if one more read of GitHub failed. And a run that an older build had stored stayed without an id when this build only confirmed it.

**Change:**

- **A new run:** the window takes the id from the snapshot of the pull requests. The loader of the snapshot has already asked GitHub for it, and loads nothing without it. So the window no longer asks by itself before it posts.
- **A run of an older build:** when GitHub shows the run that the row names, a row without an id gets the id of the App. A row that has an id keeps it.
- **One rule less:** a write no longer has to keep an older id where the writer knows none, because the writer always knows it. The trigger that copies the writes of an older build keeps that rule, since that build stores no id.
- **Nothing else that is posted changes.** A row without an id counted as a run of the server's own App before, and still does.

**Proven by:** `legion-remote-test` at `5b5ab250` (run `20270102T071556Z-5b5ab250bd1e-60bc`): `mergewindow_test` with its four parts, `mergewindow_check_states_test`, `mergebotgithub_test` and `//packages/envoy:go_vet_linux` pass.

|Test|What it does|On the code of #20257|
|---|---|---|
|`TestARunHasTheAppThatTheSnapshotNames`|The client id alone, and GitHub refuses each read of the App. The window posts a run.|fails: App 0, where 1 is right|
|`TestAConfirmedRunOfTheReleaseBeforeGetsItsApp`|A row without an id. GitHub shows its run, and nothing is posted.|fails: App 0, where 1 is right|
|`TestARunFoundAfterALostAnswerHasItsApp`|The client id alone. The answer to a new run is lost, and the next pass finds the run.|passes|

The last column is the run `20270102T073233Z-eef58cb53b55-4769` of `eef58cb5`: these tests on the code of #20257's head, `4c1ec4f8`. The third test keeps a case that an older test had, so it has to pass on both. No other test failed in that run.

**Not proven:** no run with two builds had this change. It changes no migration, no trigger and no order of writes.

## Who reads and writes the id

- **Writers** of `check_run_verdicts.app_id`: `storeVerdict` in `mergewindow/publisher.go`, and now the confirmation in `mergewindow/evaluator_state.go` (`observePublications`). The trigger of an older build's writes is unchanged.
- **Reader:** the list of a check's stored runs in `mergewindow/publisher.go`. It takes the rows of the App and those without an id.
- Search: `git grep -nw app_id <head> -- packages/envoy/internal/dispatch packages/envoy/cmd ':!*/migrations/*' ':!*_test.go'`. Every other hit is another table, a log field or GitHub's own field.

The change also corrects the description of the lock `check-run-journal` in `families.go`. The lock guards the attempts alone since #20257, and the text still named the runs too.

## Verification

- `//packages/envoy:go_vet_linux`, `mergewindow_test`, `mergewindow_check_states_test` and `mergebotgithub_test`, as above.
- @@REBASE@@

Checks: `dispatch results --issue INFRA-10507`, head `@@HEAD@@`
