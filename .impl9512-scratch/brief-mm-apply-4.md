# Brief: block mm-apply, fourth worker: in-place recovery and three no-head controls (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first, then `/legion/scratch/tmp/impl9512/brief-mm-apply.md` (the block's brief), `report-mm-apply-2.md` and `report-mm-apply-3.md` (what is built), the block `blocks/mm-apply.md` with `blocks/rows-mm-apply.md`, and spec v19 components 4 and 5.

Another worker, MmApply2, is the ONLY writer of `scan/marks_*.go`, `scan/partition.go`, `scan/routed.go`, `scan/owed.go` and `scan/export_test.go`, and is working in the same tree now. If your test needs a change in one of them, send it the exact change with `write agent://MmApply2` and go on with your other item until it answers.

Yours:
1. `TestAnInPlaceRecoveryKeepsTheMarkedSessions`, in a new test file in `scan/`, written first, at most 25 s, with every control the block names for it. `predecessor_live_test.go` drives the in-place recovery path by hand; the marks test also needs a fake clock and absence ticks (see how the takeover tests in `scan/marks_handled_live_test.go` and `scan/marks_presence_live_test.go` use a fake clock).
2. The three no-head controls for `TestANoHeadRefusalNeedsTheLeadersListing` (`scan/marks_heads_live_test.go`, already written and passing): `mm-vowner-refuse-own-view`, `mm-vowner-refuse-leaderless` and `mm-vowner-answer-unread`, as the block describes each. Each is a patch file proven in a scratch copy of the tree (copy the tree with `cp -a` under `mktemp -d` and run the test there, so you never leave a control applied in the shared tree), failing its row, then reversed.

Checks: each test by name, `-tags natslive -parallel 1 -count=1`, one at a time; `go -C /legion/workspaces/cybermonklabs/legion/infra-9512/packages/envoy vet -tags natslive ./internal/fanout/...`; `gofmt -l`; every new patch passes `git apply --check` on the shared tree.

Report path: `/legion/scratch/tmp/impl9512/report-mm-apply-4.md`, kept current.
