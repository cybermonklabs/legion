# What is left, 2 January 2027, 08:00Z
Heads, both for base main after #22047:
- First pull request: 77ef744a1c4366ce7a0031478e94b033749d3e33 (scratch/operation-keyed-for-main), seven commits on ee77cf469ba0.
- Reread: dd00649848d77de75781dd76506a80638698d260 (scratch/operation-reread), two commits more. Its control: fdf9171c5b5e46536ccfeb1d2283b83982e5ba6a (scratch/operation-reread-control).

1. keyed/src/chain_runs.sh runs j3, r1 and r2 one after the other, and writes to keyed/chain.out. j3 is for J3_HERE in pr2.md, r1 for RUN_HERE and r2 for CONTROL_HERE in pr3.md. In r2, TestAnOperationRereadsAKeptAnswerAsARowDoes must be red for `paints` only, and the cases of BeforeClaim, KeepsDecision, Resumes and Reread in TestAnOperationTakesARowsPlaceWithItsRulesForRepeatedWrites must be red.
2. When Main names the main to join: set H in after_landing.sh to 77ef744a1c4366ce7a0031478e94b033749d3e33 if it is not, and run `bash after_landing.sh <that main>`. It puts both pull requests on main and pushes them. Give Main the heads and the hand edits of the join, if any.
3. INFRA-10465 tries Reread on PATCH and DELETE /comments/{id}, by 3 January 12:00Z. Reread is due on main by 4 January 16:00Z.
4. route-form's hooks (AuthorizeBeforeRun, KeepsDecision at 7b365b986a55; BeforeClaim later) conflict with ours in api/operation_layers.go and platform/routing/binding.go: keep both. Whoever merges second takes their lines out of "no operation can state" in rowRulesNotStated, and asks for the hook in their place, with its cases.
5. #22314: whoever merges second lets a DryRunKey count as the KeyedFor of POST /issues/{key}/asks and POST /artifacts/{id}/asks in rowRulesNotStated.
6. INFRA-7486-priority-write-v1-end takes the line "PATCH /priorities/{id}" out of keptAnswers together with the old row.
7. From #21731 on, the dead-code check has no list of exceptions. The server calls each function that we add, so nothing of ours should move to a _testhooks file. deadcode_test confirms it after the join.
