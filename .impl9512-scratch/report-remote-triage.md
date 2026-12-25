# Report: triage of the remote run at legion/INFRA-9512's head 4ef5e0af (RemoteTriage)

Status: in progress.

Run: `rt-head1.full.log` (28 targets, one Bazel invocation, 7 CPU pod). Classes: (a) INFRA-8633's, (b) collateral of another test's deadline in the same binary/shard, (c) ours and deterministic, (d) ours and load-sensitive. "cap" = main's 60 s per-top-level-test case cap (`bazel/casecap/check.go`, `docs/testing/running-tests-with-bazel.md` "Case time caps": a Go case's time includes its subtests and their waits; "If a new case exceeds the cap, shorten its work or split independent assertions; do not add an exception").

Ownership rule used: a test is INFRA-8633's when it exists at stage-b 5043396c and `git diff 5043396c 4ef5e0af` changes its file only by the `native.NewContextAuthority` call form (replay/world_live_test.go, service/resolver_live_test.go, store/heads_reads_live_test.go) or not at all. Every scan/service test below marked ours is absent at 5043396c (files added by 459eea53, 466987ba, 19a8b44d, INFRA-9512).

## Table (filled as each is triaged)

| Target / shard | Test | Class | First failing line | Fix |
|---|---|---|---|---|

## Where to resume
- Table being filled from the log; then investigations of the (c)/(d) rows.
