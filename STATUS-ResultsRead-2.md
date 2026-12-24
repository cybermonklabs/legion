# ResultsRead-2 status (INFRA-7388 merged head a4c73d36)

Worktree /legion/scratch/tmp/fix-resultsread, branch infra7388-fix-resultsread. Logs in /legion/scratch/tmp/rr2.jDYjA2/.

## Commits on top of a4c73d36
- 55db5a3e51 test(dispatch/api): `_, _ =` on the nine fmt.Fprint/Fprintf calls golangci errcheck flagged (results_test.go 8, results_ci_each_head_test.go 1).
- 4694303168 fix(dispatch/api): results_ci.go reads the CI serving mode in the same statement as the project keys (`select array(select key from projects), serving from ci_lane_serving`); StagedCI false still reads no serving mode; a failed read errors "read the CI serving mode: ..."; the switch guard reads the same value. eventCIServing removed (no other caller). Approved by Main (option B). NOT YET RUN in a Job: the local `go build` did not finish before the pod replacement.

## Fails identically on main 27881922 (main's own; left as they are)
Job infra-7388-fix-resultsread-main4c (main4c.log) vs infra-7388-fix-resultsread-head7 (head7.log), same failure lines:
- TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter: GET /api/v2/projects/{key}/labels has no drive.
- TestTheMountedServerHoldsAHiddenViewerOnEveryRow: labels row blind; 537 rows, 1 blind, 92 held by no statement.
- TestTheAccessCasesReadAsTheLedgerSays: rows 8 GET /api/v2/definitions/{id} and /api/v2/me/definitions read hidden, ledger says leaks.
- TestV2RouteTour/replays/POST_/api/v2/definitions: the repeat answered 201.
Job infra-7388-fix-resultsread-main2b (main2b.log) vs head7.log:
- TestTheMergeBotGateReadsTheOneSelection: results_ci_record_gaps_test.go:444, bot reads issue_acceptance_not_passed (the test records no acceptance; GateReader always sets AcceptanceRequired, mergebot.Ready checks acceptance before Failing). Same at main.
- TestAResultDerivedFromTheRecordEqualsTodaysAnswer: the same 12 errors at main and head (6 verdict cases x 2 routes); the only difference is ci.url present in the answer and absent from testdata/results_ci_parity.json.
- TestOneCheckNameInTwoWorkflowsReadsAmbiguousNeverTheNewerPass: per LegacySettle, fails the same at main (ciParityListener lacks PublishStoredEachWithin; WithCICopies answers 503). Main said leave it.
- TestResultsRulesCostNoRequestAndOneStatementInEventMode (= main's TestResultsRulesCostNoRequestAndOneStatement): Job infra-7388-fix-resultsread-tracemain (tracemain.log) at main with main's base: head 48/47/29 vs bounds 44/42/25, the same numbers as at a4c73d36 (tracehead.log). Cause: cievents.StoreReader.Read makes 9 statements per head (controls, check_runs, check_suites, workflow_runs, runPlacements, jobSources, commit_statuses, repair_needs, receipt_uncovered); the test's costRecordReadStatements is 7. cievents/record.go is unchanged from main. After 4694303168 the head should read 47/46/28 (one fewer), still over: main's own.

## Legacy cost e2e (TestResultsRulesCostNoRequestAndOneStatement), setting step
SQL traces (pgx tracer patched into both builds in the Job only; scripts trace_patch.py, trace_group.py, e2etrace.sh in rr2.jDYjA2):
- infra-7388-fix-resultsread-trace88b (trace88b.log): 88c914da vs base 8e17eec7: base 12, head 13. The head adds the ci_check_map_heads read and the ci_read_whole_sha update, and saves one statement because its Verification-document read folds the repo_chain resolve.
- infra-7388-fix-resultsread-tracehead (tracehead.log): a4c73d36 vs base main: base 12 (main now has the same folded document read, -1, plus `select serving from ci_lane_serving`, +1); head 14 = 13 + the same serving read.
So the merge's one extra statement (the serving read) is in the base too; the bound failed because main's base already holds the saving that offset the map read. 4694303168 folds the serving read into the project-keys read: expected head 13 vs base 12.

## Left to do
1. Push 4694303168 (done in this WIP push) and run in a builds Job with main's base binaries: both cost e2e tests (`python3 $K/mk-e2e.py e2e <out> TestResultsRulesCostNoRequestAndOneStatement`, and the InEventMode test with the same pattern, -v), expecting the legacy one to pass and the event one to fail as at main.
2. Run the api tests of results*_test.go and gate_results*_test.go at the new commit (the fold touches every results read that derives CI, both modes).
3. Lint: confirm errcheck findings in results_test.go and results_ci_each_head_test.go are gone.
