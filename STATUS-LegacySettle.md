# LegacySettle status (INFRA-7388 merged head a4c73d36)

Worktree /legion/scratch/tmp/fix-legacysettle, branch infra7388-fix-legacysettle.
Commit 52f0de97d8 (on a4c73d36): the fixes below. No builds Job run yet on it (the pod is being replaced).

## Root causes found
1. "check states" lease reservation (most api legacy failures): check_states_test.go newCheckStatesRigWith called
   newCheckStatesRig (which reserves "check states" and builds a settler) and then reserved "check states" again.
   Fixed: one constructor newCheckStatesRigOf reserves it once, with the event or the legacy settler server.
2. Lint: unused helpers in check_states_ci_test.go (formerHeadsRig, goPass, goVerify, awaitClosed, wantNoRecord,
   listenerCIRig.holds, ciSettlementRig.readRequest, gatedWriter/gatedRecordWriter) were used by ours' legacy
   former-head subtests that the merge dropped when it took main's check_states_former_heads_test.go whole.
   Restored them as TestAFormerHeadOfAnOpenPullRequestKeepsItsStatesInLegacyMode (rig.ci -> rig.listener,
   newCheckStatesRig -> newCheckStatesRigWith). QF1001 in check_states.go recordCIExpiry: De Morgan form.
   errcheck in check_states_route_test.go: `_, _ =` on the 7 Fprint calls of newLegacyRouteServer (main's 7 untouched).
3. e2e (attempts #94/#93/#96/#99/#102 alias, renamed-job's top-level wait): main's listener rule
   (cistore suites_whole.go settlementReady, both modes) holds a record whose GitHub Actions run names a suite with
   no check_suite delivery; a workflow_run writes only SuiteFacts. Our legacy harness sent no check_suite and waited
   for the listener's SettledEmitted. Ruled (Main + architect): option A. serveHead and the attempts subtests now
   send a completed check_suite per Actions suite after its runs (rulesActionsSuiteWebhooks / rulesListener.postCheckSuites,
   built on main's rulesCheckSuiteWebhook + rulesSuitesOf). ResultsRead-2 told of the serveHead change.
   Architect's condition row: "a head whose workflow_run and check_suite deliveries for one of its two suites the
   harness withholds reads unread, naming the suite, and the settler asks a whole read while the listener holds the
   record" (#93; asserts the record is not settled), and "the head whose suite's deliveries were withheld settles in
   the listener once the whole read records the suite, and stores what dispatch results reads" (attemptsSettled after
   the reconcile pass).
4. TestOneCheckNameInTwoWorkflowsReadsAmbiguousNeverTheNewerPass: main's own failure (ciParityListener lacks
   PublishStoredEachWithin; webhook.WithCICopies needs a storedCIPublisher -> 503). Main ruled: leave as main's failure.

## Left
- Run the api Job (/legion/scratch/tmp/fix-legacysettle-kit/api.sh: every Test of check_states*, results_ci*,
  gate_results* test files), the e2e Job (/legion/scratch/tmp/fix-legacysettle-kit/e2e.sh, from kit/mk-e2e.py e2e,
  all ten, with E2ELOG dumps) and the package Job (/legion/scratch/tmp/fix-legacysettle-kit/pkgs.sh: cistore,
  cireconcile, delivery, webhook) at 52f0de97d8 with --second-ref 278819222e. Not yet run: compile of the api and
  e2e changes is unverified.
- TestEachCIRecordCaseGivesItsStateInLegacyMode, TestTheSettlerAsksNoWholeReadAtAFormerHead and the other listed api
  tests: expected to be the lease failure (all build on newCheckStatesRigWith/newCISettlementRig); confirm in the Job.
- The alias row in rt22 (#102): now posts the finished suite's check_suite under the alias spelling; confirm.
- Cost e2e test: ResultsRead-2's (Main).
