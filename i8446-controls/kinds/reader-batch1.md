# Fresh reader on batch 1's kits (subagent Kinds1Reader, 2026-12-25; it read only excerpts and ran nothing)

**Verdict:** four kits are sound as written. `kind-w9-k20.patch` mostly does what you want, but not exactly as the brief states it. At the base it fails at T:742, not :766. In a narrow ordering it fails at T:746 instead, or passes. Separately, the given `Q-base-3f670058.go` already contains the K2 patch, so it cannot show the clean base.

Key: R/Q/F/T = `relay_socket.go`, `relay_socket_queue.go`, `relay_socket_fixture_test.go`, `relay_socket_test.go`; @B = base `3f670058`, @H = head `e6b9db0f`; KL = `kinds-list.md`. **[INFERENCE]** marks anything that rests on gorilla, Go's standard library, nats.go, `registerV1Routes`/`apiAuth` or `testwait.Until`/`UntilGiveUp`. None of those sources was in the set.

Two facts hold for every kit:
- **R patches apply at both commits.** All four R patches carry `index b35cc3d6cf` and base line numbers. Their context lines are the same at the head, 8 lines further down (head lines 134, 312, 383 and 650). `git apply` takes that offset without fuzz.
- **Give-up at the head.** KL:21 says `UntilGiveUp`/`Context` "end at the binary's deadline less `Margin()` (30 s, or a quarter of `-test.timeout`)". With `-timeout 5m` that is ≥ 3m45s, well past every hold here.

### 1. `kind-w1-k2.patch`: `TestARelaySocketCarriesEveryValueOfAHeaderInOrder`
1. **Apply and compile.**
   - **Head:** the patch's pre-image is exactly Q@H:5-10 and Q@H:79-84 (`socket.queue[0] = queuedFrame{}` … `socket.queueMu.Unlock()`, blank line, `socket.remember(next.msg.Reply)`).
   - **Base:** the given Q@B is the patched file, not the clean base. Q@B:8 already has `"time"`, and Q@B:83-86 already has `if socket.session == "ses_edge_headers" { println("FORCED K2: …"); time.Sleep(6 * time.Second) }`. Apart from those lines it matches Q@H. KL:215 says "`Q` is the same file at M and H". If that is true, the patch applies at a clean base. Applied to the file as given, hunk 1 fails, because the line after `"sync/atomic"` is `"time"`, not a blank line.
   - **Compile:** Q@H does not import `time`, so the added import is needed and is not a duplicate. `session string` is a field at R@B:230 and R@H:238.
   - **Scope:** it adds only the import, the hold and its print. The hold applies to *every* message of the session, not "the first message" that KL:215 describes. The head therefore waits about 6 s per message, about 12 s in all.
2. **Base.**
   - **Waits before the target:** the open's dial (`HandshakeTimeout: 5 * time.Second`, F@B:257), `client.ping()` (1 s client write), `<-client.pongs` (T@B:1336, no bound) and `publishRelayFrame`'s `conn.Flush()` (F@B:567). No message is queued until the publish at T@B:1339, so the hold delays none of them.
   - **First failure:** F@B:432-433, `case <-time.After(within): c.t.Fatalf("no frame arrived within %s", within)`. It is reported at T@B:1340 as "no frame arrived within 5s".
   - **Other ways out:** nothing closes the socket during the hold (see point 4), so the `<-c.closed` branch cannot fire. The base passes only if the test goroutine starts `next` more than 1 s after the pump dequeued the message.
3. **Head:** `client.subscribed` uses `testwait.Receive`, the flush uses `FlushWithContext(testnats.Context(t))`, and both waits are `client.next(testwait.UntilGiveUp(t))` (T@H:1383). It passes. No head check can fail unless the socket closes, and it does not.
4. **Margin:** nominally 1 s (6 s against 5 s). The 5 s timer starts after the flush returns. The hold starts at the dequeue, which can come a fraction of a millisecond earlier [INFERENCE], so the margin can be just under 1 s.
   - **10 s write deadline:** set inside `write`, after the hold (R@B:579 `SetWriteDeadline(time.Now().Add(socket.sockets.writeWait))`). Clear.
   - **10 s `pongWait`:** `checkEvery` is 100 ms (F@B:133, F@B:195), so the watch pings every 100 ms (R@B:657, R@B:681). The client's reader answers (F@B:335-337), and the pong handler extends the deadline (R@B:298-299). The reader is not held. Clear [INFERENCE: gorilla's default ping handler].

### 2. `kind-w2-k6.patch`: `TestARelaySocketClosesOnABinaryFrame`
1. **Apply and compile:** the context is R@B:642-647 and R@H:650-655, the same text at both. The changed head line 656 (`socket.sockets.writeControl(…)`) is outside the hunk. `websocket.CloseUnsupportedData` is already used at R@B:314. It adds only the hold and its print, keyed to code 1003 and `ses_edge_binary`.
2. **Base.**
   - **Waits before the target:** dial (5 s), `subscribeOwn` (a 1 s ping write, then `<-c.pongs` with no bound) and `sendRaw`. The hold starts only once the reader has read the binary frame and called `end(1003)` (R@B:314), so it delays none of them.
   - **What the hold stalls:** it sits after `close(socket.done)` (R@B:640), so the watch and the pump return (R@B:667). The hold stalls only the reader.
   - **First failure:** F@B:466-467, `c.t.Fatalf("the socket was still open %s later", within)`, reported at T@B:1086 as "the socket was still open 5s later". No frames are sent, and the TCP connection is not closed in 5 s.
   - **Can it pass?** Only if the test goroutine stalls more than 1 s between `sendRaw` and the start of `closeCode`.
3. **Head:** `closeCode(testwait.UntilGiveUp(t))` (T@H:1126). The close comes about 6 s later with code 1003, so it passes. The non-close branch at F@H:550 would need the connection to drop without a close frame, and nothing drops it.
4. **Margin:** nominally 1 s; it can be microseconds under that if the server reads the frame before `sendRaw` returns.
   - **`pongWait`:** extended to 10 s at the binary read (R@B:312). The reader reads again after 6 s. About 4 s clear.
   - **Close grace:** the deadline (R@B:647, `deadline := time.Now().Add(socket.sockets.closeGrace)`) is taken after the hold. Clear.
   - **Pings:** the watch has already exited, so there are none.

### 3. `kind-w3-k12.patch`: `TestANonEdgeListenerServesNoRelaySocket`
1. **Apply and compile:** the context is R@B:126-131 and R@H:134-139, the same text at both. `time` is already imported. It adds only the hold and its print.
   - **Not session-keyed:** the handler is still `func(w http.ResponseWriter, _ *http.Request)`. The hold delays every request to the nil route, from any test. That is harmless when this test runs alone.
   - **Reachability unverified:** these files do not show that `registerV1Routes(routes, &listenerDeps{}, …)` (T@B:1361) mounts `relaySocketRoute(nil)`, or that `apiAuth` lets the request reach it. Only KL:379 says so. The "FORCED K12" print will confirm it.
2. **Base.**
   - **Wait before the target:** the GET at T@B:1366 (`http.Get`) reaches the same handler first. It is 6 s late, but nothing bounds its answer (KL:381). It passes.
   - **First failure:** the dial at T@B:1374-1375 gives up at 5 s with no response. The failure is T@B:1376: "an upgrade of /v1/sessions/ses_not_on_an_edge/relay on a listener that is not an edge = <timeout error> (no response), want 404" [INFERENCE: the exact gorilla error text]. The 5 s timer starts before the TCP connect, and the 404 comes at least 6 s after the request arrives, so the base cannot pass, however loaded the machine is.
3. **Head:** the GET uses `server.Client().Do` with `testwait.Context(t)` (T@H:1413), and the dial uses `HandshakeTimeout: testwait.UntilGiveUp(t)` (T@H:1421). Both get their 404 after about 6 s. `rig.open` then goes to an edge listener, which `serve`s and is not held. It passes, and no head check can fail.
4. **Margin:** at least 1 s, plus the connect and request time. No other fixed limit sits on this path at either commit [INFERENCE: `DefaultTransport`'s 30 s bounds only the connect].

### 4. `kind-w5-k19.patch`: `TestARelaySocketWhoseSubscriptionFallsBehindClosesSlowConsumer`
1. **Apply and compile:** the context is R@B:375-380 and R@H:383-388, the same text at both. It adds only the hold and its print.
2. **Base.**
   - **Waits before the target:** the dial (F@B:575, 5 s) finishes before the sub is sent. `WriteJSON` is unbounded. `openSocket` (`Holds`, F@B:501) does not depend on the hold, because `attach` (R@B:185) runs before `read()` (R@B:191).
   - **Target:** `awaitSubscription` waits `testwait.Holds(listenerWaitBound(t), 10*time.Millisecond, …)` (F@B:520). That bound is `testwait.Bounded(t, time.Minute, time.Second)` (listenerWaitBound file), which is 1 min with a 5 min deadline. `Holds` checks once more after its deadline (`return condition()`, testwait legacy:63) and still finds no sub.
   - **First failure:** F@B:529, "the socket of ses_edge_slow_consumer took no subscription", reported at T@B:845.
   - **Can it pass?** Only with a stall of about 2 s on the test side.
3. **Head:** `openSocket` and `awaitSubscription` use `testwait.Until` (F@H:592, F@H:606), and `dialStalled` uses `HandshakeTimeout: testwait.UntilGiveUp(t)` (F@H:658). It passes after about 62 s, and no head check can fail.
4. **Margin:** about 2 s (62 s against 60 s, less the ≤ 10 ms `openSocket` poll).
   - **`pongWait`:** `withCheckEvery(time.Hour)` (T@B:841) makes it 3 h, so there are no pings or checks during the hold.
   - **Flush and grace:** the 5 s subscribe flush (R@B:383) runs after the hold. The close grace is 1 h.
   - All clear.

### 5. `kind-w9-k20.patch`: `TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace`
1. **Apply and compile:** the context is R@B:304-310 / R@H:312-318 and R@B:375-380 / R@H:383-388, the same text at both. `err` is in scope from `kind, data, err := conn.ReadMessage()`. It adds the hold and two prints, which the brief allows.
2. **Base.**
   - **Setup:** the row sets no `withCheckEvery` (T@B:736), so `checkEvery` stays 100 ms and `pongWait = max(3*100ms, 10s)` = 10 s (R@B:289-290, R@B:47). The deadline is set again when the sub frame is read (R@B:312). The reader then calls `subscribe` from `handle` (R@B:317) and sleeps 11 s, so the deadline passes during the hold.
   - **Wait the hold passes through:** `awaitSubscription`'s 1 min `Holds` (F@B:520), with 49 s to spare. The dial and `openSocket` are not affected.
   - **What happens after the hold:** the sub is stored (R@B:394). The reader's next `ReadMessage` fails at once, and the reader calls `end(0, "")`, which closes the connection (R@B:641-642).
   - **First failure:** T@B:741's `SetReadDeadline` hits the closed connection, and T@B:742 fails: "hold the socket's read deadline while establishing the blocked writer: set tcp 127.0.0.1:N: use of closed network connection" [INFERENCE: text]. Both subtests do this.
   - **T:766 is not reachable this way.** KL:519's claim of ":742 or :766" does not hold for this hold. If T:741 wins, it moves the deadline an hour away, so the read deadline can no longer end the socket.
   - **Other orderings:**
     - If T:741 runs after the read error but before `conn.Close`, the socket is already ended. T@B:746 `testwait.Until(… frames > 0)` then never holds and fails only at the give-up, about 4 min in.
     - If T:741 runs before the reader's read, the run passes. That window is a few microseconds.
3. **Head:** the rig sets `withCheckEvery(testwait.PastTheRun)` and turns off the other fixed waits (T@H:757-760), so `pongWait` is 72 h. `dialCounted` and `testwait.Until` give-up-bounded waits carry the hold. It passes, and no head check can fail. The read print will also appear at the head at teardown, saying "use of closed network connection", not "i/o timeout".
4. **Margin:** at least 1 s past `pongWait`, since the next read comes after 11 s plus the flush.
   - **Ping `writeWait` (10 s):** not reachable; see point 5.
   - **5 s flush:** runs after the hold.
   - **`awaitSubscription` (1 min):** 49 s clear.
   - **Upgrader's 10 s:** used for the 101 response, before the hold.
5. **Read deadline, not ping:** the pings never block.
   - **Gate open during setup:** the pings go through `heldConn.Write`, which waits only `if gate := c.held.current(); gate != nil` (F@B:704). The gate is created only by `held.hold(t)` (F@B:639), at T@B:744, after setup.
   - **Tiny writes:** a ping is a 2-byte frame. About 110 pings in 11 s fit easily in a loopback socket buffer, so a client that reads nothing cannot fill it [INFERENCE].
   - **No pongs:** the stalled client has no reader, so no pong ever extends the deadline.
   - **Printed text:** "FORCED K20: the socket's read ended: read tcp 127.0.0.1:<srv>->127.0.0.1:<cli>: i/o timeout" [INFERENCE: gorilla `hideTempErr` keeps the `net.OpError` text].

### Strongest risk
The K20 race at T@B:741 is the strongest risk. The test sees the sub within its 10 ms poll, while the reader fails its read and closes the connection within microseconds. If T:741 lands inside the window covering the `println` and `end()`, the base fails at T:746 at the give-up, about 4 min in, rather than at the setup line. If T:741 lands before the read, the base passes. I estimate either happens in about 0.5–3 % of subtests [INFERENCE], so two subtests per run and three runs make a deviation possible. Record T:742 as the expected base line, not :766. Check the run's T:742 text and the "i/o timeout" print on every base run.
