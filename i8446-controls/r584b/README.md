# Row 584(b): four forcings and the head's AwaitArmedAt change (INFRA-8446 d14e8c90; INFRA-7852 e4cbb8a8; INFRA-8086 f1c875cb)

The four checks are in `TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace` (`relay_socket_test.go:712` at main).
Base: `00940de753ea`, the merge base of the prepared merge `e812cf1362c8`; main `3f670058` is the same in every file these kits touch.
Each kit applies unchanged with `git apply` at `00940de753ea` and at `e812cf1362c8`.
Run (run-584-base.sh): `CGO_ENABLED=1 GOGC=20 GOMAXPROCS=2 GOFLAGS=-p=1 go test -race -count=1 -v -timeout 3m -run '^TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace$' ./cmd/listener`, one kit at a time.

| Kit | sha256 | Hold | Base run (one, unrecorded, 2026-12-25) |
|---|---|---|---|
| broker.patch (patch-id 7c895f47c8b302a7582acc3f2b83d023ba05a729, e8a65d71's F-584 as recorded) | 150b4d5d09d30431d366d11b9cd3d88af58acfbaed121ab2b9688abb625c43ab | the broker's first answer after the revoke comes 1.5 s late | FAIL `:791` "the connection was still open 2.2s after a revoke, want it dropped within 2.2s"; the stop row passes |
| stop.patch | 3d60734d3b8b56e6799503a84b09d20df1541f085488f15a7ad8cd7fa88c09bb | `end()`, after the `code == 0` block, for `websocket.CloseServiceRestart` only: 1.5 s before the close write | FAIL `:730` "the listener's stop did not return ... within 2s" and `:791` "still open 2.001s after the listener's stop, want it dropped within 2s"; the revoke row passes |
| pump.patch | 710637f5575e816a139c9fb3323295ff046c5f6233aa488fa9f356a3a0576c0a | the pump waits 3 s before it returns on a failed write (`relay_socket_queue.go:99`) | FAIL `:796` "the socket was still held after the close and the gate's release", in both rows |
| ping.patch | 15aae17711deef477631f0994d8f84321d39d05dbbe5f4111a9b8eee1c8f9b49 | a wrapper conn where the fixture installs the gate: once the gate is shut, the first data write sleeps 20 s holding gorilla's write lock before the gate sees it; until then the gate is read once in the wrapper, and every ping and every open-gate write goes to the inner conn | FAIL `:766` "the socket ended before the close was requested", in both rows |

- The ping kit fixes the order (the data write takes gorilla's write lock before the ping): no ping and no write made while the gate reads open can wait at the gate before the first gated data write. A run counts only if its log shows "FORCED 584-ping: the data write waits 20 s" and the `:766` text. Margin: the ping's 10 s write deadline against the 20 s hold.
- Every kit prints a FORCED line; each run's log shows it. The pump and ping kits print theirs once per subtest, so twice in a run of the whole test.
- Run the test alone (`-run` as above): the stop kit holds every `end(websocket.CloseServiceRestart, ...)`, the pump kit every failed pump write, and the ping kit every rig built `withHeldWrites`, so other tests of the package would see the holds too.
- The ping kit spends 20 s per subtest inside a give-up wait (`:750` at the base, `:770` at the head): a run needs more than 40 s of give-up.
- The head arms run at the round's pushed head, which holds head-awaitarmedat.patch: the revoke subtest checks each check timer's armed time with `fake.AwaitArmedAt(..., fake.Now().Add(testwait.PastTheRun))` at `:728` and `:734`, so a product that ignores `relaySocketCheckEvery` (a fixed 20 s, `relaySocketCheckDefault`) arms its ticker at start + 20 s and gives up at `:728` (clock/ticker.go:26-27, :36-39, :52-54; clocktest.go:280-284; the expiry timer is on the real clock, relay_socket.go:128).
- Readers (fresh-reader subagents that ran nothing): Kit584Reader on all four; Ping584v3Reader and Ping584v4Reader on the ping kit's revisions.
