# CmdTests status (INFRA-7388 fix at a4c73d36)

Worktree: /legion/scratch/tmp/fix-cmdtests, branch infra7388-fix-cmdtests.

## Commits on a4c73d36
- b471b00549 githubapp poll_test.go, objects_test.go: `_, _ =` on the 5 restored `fmt.Fprint` calls and `t.Parallel()` in the 4 restored TestCommit* tests and both objects_test.go tests (the lint findings main's files lack). `go test ./internal/dispatch/githubapp` passed in the pod after the change.
- 713d167e7c cmd/dispatch/ci_staged_cutover_e2e_test.go: both staged-cutover tests now write the legacy record as the listener records a GitHub Actions run (run with App 15368 and suite 61002, the suite's completed delivery with 1 latest run, the workflow run's suite event: pull_request, .github/workflows/ci.yaml). No assertion changed. NOT YET RUN in a Job.

## Findings
- The 8 cmd22 tests (6 backfill, TestEveryGitHubCallerCountsUnderItsOwnKind, TestWindowWithNoRepositoryPostsNothing) fail identically at main 278819222e: Job infra-7388-fix-cmdtests-0, log /legion/scratch/tmp/fix-cmdtests-work/both0.log. Main ruled them out of scope.
- Cutover e2e at a4c73d36 (Job infra-7388-fix-cmdtests-1, log /legion/scratch/tmp/fix-cmdtests-work/cutover1.log): legacy phase answers read_failed ("the CI record holds no facts of check suite 61002"), keyless legacy state "no" (App-less run proves nothing). At main (Job infra-7388-fix-cmdtests-2, log /legion/scratch/tmp/fix-cmdtests-work/cutover2-main.log) both pass.
- Event phase, switch, rollback asserts already passed at the head.

## Left
- Run /legion/scratch/tmp/fix-cmdtests-work/final.sh in a Job at 713d167e7c (vet -tags e2e ./cmd/dispatch, go test githubapp+mergebot+cievents, the two cutover e2e tests). mergebot in the pod timed out at 10m in storetest (pod Postgres), so run it in the Job.
- Pushes are slow: the pre-push `legion leak-check` ran over 5 minutes.
