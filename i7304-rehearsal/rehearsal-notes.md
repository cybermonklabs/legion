# Rehearsal of the merge of main (after big-1) into #6820

The rehearsal is commit 7c50f31fa4616fb29133f62e7c140eba5c1ffbca on the scratch branch legion/INFRA-7304-r (parents: f8f43c49, the merge of big-1 tip 22436a41 into aaf3fcd5). It is not for #6820: the real merge takes each conflicted file from it (git checkout 7c50f31f -- <file>), then reviews what main changed since big-1. The scripts below are on that branch too, under i7304-rehearsal/.

Rehearsal commit: merge of refs/train/check/big-1 22436a41 into aaf3fcd5, rerere on.
16 conflicts, resolved:
- api/broadcasts.go: our signature (recoveryHandle[broadcastRecovery]) + main's lineending.ToLF.
- api/going_plan_store_test.go: both imports (pgx/v5, pgxpool).
- api/issue_ask_lifecycle.go: ours, store.AsideFromAttempt (main: WithoutBeforeCommit; ours has none).
- api/issue_route_status.go: main's roster fetch, ctx threaded to goReadWorker(ctx, ...) via fetchRouteRosterAhead and startRouteRosterFetch.
- api/route_api_v1_issues_{key}_status-change+post.go, route_api_v2_issues_{key}+patch.go: main's description texts + our Recovery binding.
- api/route_api_v2_projects_{key}_legion-outages+post.go: main's Shape refusals (409, 503) + our Recovery binding, no Handler/Replay.
- api/testdata/asof_corpus_derive.test.sql: no begin/commit (ours), main's tables and comment content.
- delivery/pull_request_heads.go: main's execDiscoveryWrite.
- delivery/window_apply.go: our signature (runs legacyCheckRuns, no log) + main's readiness invalidation.
- routes/router.go: main's api.NameCaller around our write-mount wrappers; csp keeps ours.
- routes/BUILD.bazel, store/BUILD.bazel: both deps.
- store/store_test.go: main's builtFixtureMigrations, build(useBaseline), SetLockingDeadlineForTest; our RunStoreTestsForTest; no removed docs back.
- store/storetest/storetest.go: main's WithBuildDeadline and readRoleGrants step, without the docs our sweep removed.
- lint/keyedwrite/keyedwrite.go: ours (list generated), regenerate.
Beyond the hunks (rehearsal-extras.py): main's new store.WithoutBeforeCommit calls -> store.WithoutAttempt (close_checks.go, branch.go, commit_pull_reads.go, pull_request_heads.go x2); ctx threading in issue_route_status.go; pgmigrate.PanicOnZeroDeadlineCutsForTest in store's TestMain (tx_test.go).
Commands after: go generate ./internal/dispatch/store; gofmt -w on route_api_v1_deploys+post.go, route_api_v2_deploys+post.go, legion-outages; go run ./cmd/dispatch openapi (2 test-route docs stale); gazelle; vet passed on api, delivery, routes, store/..., keyedwrite, cmd/dispatch.

## Rework guard (architect's rulings 4973981a and cc2753f1)
Reason entries for main's close gate (rehearsal-reasons.py adds them): GitHub reads (a), the listener read (b), and the cache writes (c).
Reader check for (c), on big-1's code:
- branch_commits.checked_at: branch.go:183 counts a row fresh while now - checked_at < BranchCommitStaleAfter, or on_branch; a later stamp is only a newer read.
- commit_pull_reads.not_before: AnsweredCommitPulls (commit_pull_reads.go:223) reads answered rows with not_before > now and keeps the earliest; the upsert keeps greatest(...); the sweep deletes not_before <= now. A later not_before is a later settled read.
- pull_request_link_reads.generation: window_reconcile.go:1796 orders by due_at, generation; :1856 and :1863 delete or move a read only where generation still equals the one it took, so a later generation is a newer request the older read leaves standing.
- pull_request_heads.checked_at: offer order (pull_request_heads.go:1676, parent_pull_requests.go:125), staleness (parent_pull_requests.go:123), null tests, and greatest(checked_at, event_at) for the newest copy (:1331); the upsert keeps the newer read (:701, :712).
- commit_holds: on conflict do nothing.
No reader counts stamps or treats a moved value as a different fact.

## After the reasons
Second rehearsal commit: rehearsal-reasons.py's 13 reason entries and listseed (main's new storetest/listseed, a seed library loadtest and tests use, not linked into the server and not importing testing) added to unlinkedHarnesses beside legionbench, since the trace counted listseed.unboundedWrites as an implementation of refs.Execer reached from removeArtifact. With both: 9 of 9 guards pass, lockwaits, keyedwrite, dispatchboundary and code-rules pass.
