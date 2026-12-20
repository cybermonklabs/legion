# Round 4, worker ProdBus: W1, the size rule's one table test and the precedence fix

Read `/legion/scratch/tmp/i8446/r4/common.md` first: its limits and rules are part of this brief, except that you change repository files in your own workspace, below.

## Requirements (read whole, raw)
- W1: `/legion/scratch/tmp/i8446/r4/l10.txt` (the table over every send path, derived from the call sites; the condition that tells each path's own check from nats.go's refusal), `l12.txt` (the cells, including the no-subscribe cell's `/subsz` count on a server of the cell's own), `l14.txt` (the product fix: one precedence in the shared `checkPayload` path; which earlier tests stay; the one fold allowed).
- The tester's round-3 findings W1 answers: `/legion/scratch/tmp/i8446/r4/tester-r3/findings-r3.md` and the plants `plant-sizefirst/`, `plant-aftersub/`, `plant-hdr/` under `/legion/scratch/tmp/i8446/r4/tester-r3/`. Each plant must fail your table (run each once, below).
- Guides: `packages/envoy/AGENTS.md`, `docs/testing.md`, `docs/testing/a-product-bound-a-test-does-not-measure.md`, `docs/testing/a-go-test-that-opens-a-nats-client.md`.

## Workspace and writable paths
- Workspace: `/legion/scratch/tmp/i8446-r4-prodbus` (jj workspace `i8446-r4-prodbus`, `@` empty on the merge head the implementer names in your task message). jj: `jj -R /legion/scratch/tmp/i8446-r4-prodbus ...`. Leave your change undescribed in `@`; do not run `jj new`, do not commit, push or move bookmarks.
- Writable: `packages/envoy/internal/bus/**` (product and tests; one new test file for the table, named as `l10.txt` says it is owned: a file of its own), `packages/envoy/docs/architecture.md` and the existing fragment `packages/envoy/.changes/unreleased/INFRA-8446-Fixed-20261218-235000.yaml` only where the precedence changes what they say. `internal/bus/BUILD.bazel` is left to the implementer (Gazelle).

## What to build
1. The table test `TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext` in its own file, its path list derived from the call sites of `checkEnvelopePayload` and `checkPayload` at the head plus the relay frame (the test reads that list or holds it with a comment naming how it was derived and a check that fails when a call site is added or removed: choose one and say why in your report), every cell `l12.txt` names.
2. The precedence fix in `checkPayload`'s callers (`window.send` and `window.request`): keep the size verdict, read `w.expired()` after the read, and only then return the size error.
3. Keep the single-path tests; fold none unless `l14.txt`'s one exception is clearly better, and say which.

## Checks (pod, one at a time, under the lock)
- `gofmt -l`, `go vet ./internal/bus/ ./internal/dispatch/outbox/`.
- Compile `./internal/bus/` once with `-race`; run the table by name once under `-race`, then each existing test of the window send, the window request, the forward, the raw write and the stored and core publishes by exact name, one per run (`-test.list` for the names).
- Two size checks call `advertisedMaxPayload` directly rather than through `checkEnvelopePayload` or `checkPayload`: `PublishCI` (`ci_publish.go:44`, which then calls `publishStoredEnvelope`) and `tooLargeUnder` (`nats.go:3835`, reached from `:3822` and `:3831`). The plan's derivation does not list them. Do not add rows for them on your own: name each in your report with whether a message past the limit can reach a wait or a context read before that check, so the implementer can raise it with the tester.
- Red first (`skill://test-driven-development`): the table's cells that the precedence fix makes pass fail at the merge head before the fix; record the failing lines.
- The three plants: lay each one over your head's `async.go` (rewrite the plant from your head, as W4 says, so it differs from the head's file by its one change) and run the table once under `-race`; each must fail at the cell it targets.

## Report
`/legion/scratch/tmp/i8446/r4/prodbus-report.md`: the change id, diff stat, the red run, every check's command and result line, each plant's outcome, and anything the plan asks that you could not do. Skills: `skill://test-driven-development`, `skill://legion-fast-feedback`, `skill://verification-before-completion`.
