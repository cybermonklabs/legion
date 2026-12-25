# One control for each way of waiting (INFRA-7852 edf6db76; flake-rules-md v4, section 4)

The ways and kinds are INFRA-8446's kinds post (dispatch://INFRA-8446/comment/7f5dbb9e, artifact `fixed-wait-kinds-md` v1); the sites are the implementer's choice (38f50a69).
Base: `main` `3f670058875b`, the merge base of #10646's head `ce2be6848f66`.
Head: `ce2be6848f66fa0dcef7c3aa766b66d6730cc4dd` (its tree is `e6b9db0f1015`'s, the tree the readers read as the head).
Each kit applies unchanged with `git apply` at both commits (`git apply --cached --check` on each commit's tree, 2026-12-25).
Base run (`run-kinds-base.sh`, one kit at a time, from `packages/envoy` of a worktree at the base, reset before each kit): `CGO_ENABLED=1 GOGC=20 GOMAXPROCS=2 GOFLAGS=-p=1 go test -race -count=1 -v -timeout 5m -run '^<Test>$' ./cmd/listener`.
Each base run is one, unrecorded; the counted 3 and 3 are the tester's.

| Way | Kit | sha256 | Test | Hold | Base run at `3f670058` | Head's wait |
|---|---|---|---|---|---|---|
| 1, a frame or pong read beside a timer of the test (K2) | `w1-k2.patch` | `a2bdfb2403829269df2094ec89aac8d92830cd7e1173aa87dfab40215095e7e4` | `TestARelaySocketCarriesEveryValueOfAHeaderInOrder` | the pump holds each message of `ses_edge_headers` 6 s before its write | FAIL `relay_socket_test.go:1340` "no frame arrived within 5s" (5.72 s) | `client.next(testwait.UntilGiveUp(t))` |
| 2, a close read beside a timer of the test (K6) | `w2-k6.patch` | `e35a2b684332645e08c470faaf4ddf910952ada2085c2d6f5b061a9f921c9108` | `TestARelaySocketClosesOnABinaryFrame` | `end()` waits 6 s before its 1003 close write on `ses_edge_binary` | FAIL `:1086` "the socket was still open 5s later" (6.42 s) | `closeCode(testwait.UntilGiveUp(t))` |
| 3, the websocket dial (K12) | `w3-k12.patch` | `989681efd60aee75a19f00ed3e5f6c46d9e8bbbfd3eadd1d4f5191ebd9181836` | `TestANonEdgeListenerServesNoRelaySocket` | the non-edge listener's relay route answers 6 s late (the GET and the dial each print the line) | FAIL `:1376` "an upgrade of /v1/sessions/ses_not_on_an_edge/relay on a listener that is not an edge = read tcp ...: i/o timeout (no response), want 404" (12.01 s) | `HandshakeTimeout: testwait.UntilGiveUp(t)` |
| 5, `Holds` with a fixed bound (K19) | `w5-k19.patch` | `5f141bfb5afe330967dcf06786a9c268dfa571fa6c6409e6f4c37d4d740f18bb` | `TestARelaySocketWhoseSubscriptionFallsBehindClosesSlowConsumer` | `subscribe` holds the sub of `ses_edge_slow_consumer` 62 s before it stores it | FAIL `:845` "the socket of ses_edge_slow_consumer took no subscription" (60.64 s, `awaitSubscription`'s 1 min `Holds`) | `testwait.Until` |
| 9, the product's read deadline (K20) | `w9-k20.patch` | `d72e8f5fef3ad421b54d40ddbd5147299079c7447f0c259611bac0f22926a1e6` | `TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace` | `subscribe` holds row 584's sub 11 s, past the 10 s read deadline (`pongWait`); a second line prints the read's error | FAIL `:740` "the socket of ses_edge_reads_nothing took no subscription" in both subtests (60.5 s each), each after "FORCED K20: the socket's read ended: ... i/o timeout" | `withCheckEvery(testwait.PastTheRun)`, so `pongWait` is past the run |

- Each kit prints a FORCED line, and each base log here shows it.
  Run each test alone (`-run` as above): K12's hold is on the non-edge route of every listener, and K2's on every message of its session.
- K20: the reader (reader-batch1.md) expected `:742`; the base run failed at `:740`.
  After the 11 s hold the sub is stored, the reader's next read fails at the passed deadline, and `end()` clears the socket's subs within microseconds, so `awaitSubscription`'s 10 ms poll never sees the sub.
  If a poll lands inside that window, the run fails at `:742` instead ("hold the socket's read deadline ... use of closed network connection").
  Either line is the first check the forcing reaches; a counted base run also shows "the socket's read ended: ... i/o timeout".
- The reader's copy of `relay_socket_queue.go` at the base carried K2's hold, because it was copied while K2's base run held the worktree.
  The patch applies to the clean base: the check above is on the commit's own tree.
- Readers: subagent Kinds1Reader (fresh-reader, ran nothing), reader-batch1.md; subagent Kinds2Reader on the next batch, reader-batch2.md.
