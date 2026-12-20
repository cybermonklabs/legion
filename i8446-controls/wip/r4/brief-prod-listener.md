# Round 4, worker ProdListener: W6, the live wrong-subscription test's barrier, and W7, cleanup joins that wait on the give-up

Read `/legion/scratch/tmp/i8446/r4/common.md` first: its limits and rules are part of this brief, except that you change repository files in your own workspace, below.

## Requirements (read whole, raw)
- W6: `/legion/scratch/tmp/i8446/r4/l24.txt` (the round trip on B's NATS connection after its refused frames and before Dispatch's no-responders request; its control's stray SUB queued without a flush; the non-live same-order test and its plant; the small case before the root's lift).
- W7: `/legion/scratch/tmp/i8446/r4/l26.txt` (the join form: `testwait.Receive` on the give-up in passing tests, at most `testwait.CleanupShare` only once `t.Failed()`, as `packages/envoy/cmd/cipher/secret_tty_linux_test.go:222` and `:245-259` do; the six sites at `3bd920b6`, which the merge of `main` may have moved: find each by its content).
- Guides: `packages/envoy/AGENTS.md`, `docs/testing.md`, `docs/testing/a-product-bound-a-test-does-not-measure.md`, `docs/testing/unix-sockets-in-go-tests.md`.

## Workspace and writable paths
- Workspace: `/legion/scratch/tmp/i8446-r4-listener` (jj workspace `i8446-r4-listener`; the implementer moves its `@` onto the merge head before your task starts and names that head). Leave your change undescribed in `@`; no `jj new`, commit, push or bookmark move.
- Writable: `packages/envoy/cmd/listener/relay_socket_live_test.go`, `relay_socket_test.go`, `relay_socket_fixture_test.go`. For W6's plants, write each as a unified diff against your head under `/legion/scratch/tmp/i8446/r4/plants/` (`w6-live-unflushed-sub.patch` for the live test, `w6-nonlive-unflushed-sub.patch` for the non-live one), not in the repository.

## Checks (pod, one at a time, under the lock)
- `gofmt -l`; `go vet ./cmd/listener/` and `go vet -tags natslive ./cmd/listener/` (the live test compiles only under that tag).
- Compile `./cmd/listener/` once (no `-race`: its race binary is about 4.7 GB, so race runs go to a `builds` Job later); run by exact name, one per run, every test whose body or helper you change (W7's joins sit in fixtures many tests call: list the tests that reach each changed join and run each once; if that list is over about 15 minutes in the pod, run the first five and give the implementer the rest as a list).
- W6's non-live test with its plant, once without `-race` (a run that counts as no catch; the counted run is the implementer's later Job), and without the plant.
- The live test cannot run here (it needs the host Docker daemon). Its case before the root's lift is the `natslive` vet.

## Report
`/legion/scratch/tmp/i8446/r4/prodlistener-report.md`: the change id, diff stat, each changed join with its before and after, the tests that reach each, every check's command and result line, the plant patches' paths and outcomes, and the list of tests left for a Job. Skills: `skill://test-driven-development`, `skill://legion-fast-feedback`, `skill://verification-before-completion`.
