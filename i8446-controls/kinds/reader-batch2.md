# Fresh reader on batch 2's kits (subagent Kinds2Reader, 2026-12-25; it read only excerpts and ran nothing)

# Review of the five forcing kits for #10646's fixed waits

K15 and K26b hold up on a source reading. K17 holds up, but the files cannot settle two of its risks. For p5200, the files do not show that the base fails at the three named lines. **K22 cannot work: the head fails too.**

**Before the runs:** `R-base.go` is not clean `main`. Its lines 645-648 still carry another kit's hold: `println("FORCED K6: end() waits 6 s before its 1003 close write")`. `R-head.go` does not have it. The hold fires only for close code 1003 on `ses_edge_binary`, so no kit here reaches it. But a base worktree that still carries it is not `main`'s bytes. Reset it before the runs.

`dpop.go` and `role_takeover.go` came as one copy each. That they are the same at both commits rests on the map, not on a file I read.

## 1. K15 (`kind-w4-k15.patch`): sound

1. **Applies and compiles at both.**
   - Hunk 1's context (`t.Helper()` / `end := boundOf(t)` / `options := slices.Concat(...)`) is at nats.go base :1333-1335 and head :1351-1353.
   - Hunk 2's context (`}()` … `js, err := conn.JetStream(natsgo.MaxWait(readWait))`) is at base :1346-1354 and head :1364-1372. The text is the same; only the offset differs.
   - `type endDialer struct{ end waitEnd }` is at base :1295 and head :1313. `net`, `sync/atomic`, `time` and `fmt` are imported at both.
   - The patch appends `SetCustomDialer(forced)` after `endDial(end)`, so it replaces that dialer. Its inner `endDialer{end: end}` keeps the same dial and deadline. The patch adds only the hold and its print.
2. **Keyed by `t.Name()`, but every `connectAs` under that name builds its own dialer.** Three connections get a hold, each with its own `held` flag, so none uses up the publisher's hold:
   - The first `testnats.URL(t)` does `Connect(t, uri).Close()` (nats.go:189). After arming, the close makes its readLoop's read return, so it prints "FORCED K15: the publisher's first read…" and sleeps 12 s in a closed connection. That is the first FORCED K15 line in the log, and it is not the publisher's.
   - The publisher (C:169) is the target.
   - `deleteStreams` runs in cleanup (nats.go:251) on `Context(t)`, so cleanup takes 12 s longer and does not fail.
   - Not checked: `newSessionConsumerRigOn` is not in the files.
3. **Base fails at the flush.** `armed` is set only after `AwaitJetStream(t, conn)` returns, so reads in the CONNECT/INFO handshake, in the `until` retries and in AwaitJetStream all see `armed == false`. Between arming and the flush the publisher only writes (C:176, :182), so the first server bytes after arming are the PONG to Flush's PING. The only other candidate is the server's first PING: `DisableShortFirstPing` is set only `if opts.AuthCallout != nil` (nats.go:966-968), so it arrives about 2 s after connect [INFERENCE: nats-server]. That matters only if arming to Flush took about 2 s. The result is C:185 `publisher.Flush()` (10 s) → C:186 `t.Fatalf("flush the frames: %v", err)`, read as "flush the frames: nats: timeout" [INFERENCE: nats.go]. Nothing before the flush waits, so the base cannot pass.
4. **Head passes only through give-up waits.**
   - C@H:186 `FlushWithContext(testnats.Context(t))` runs to the test deadline less min(30 s, half of what is left) (nats.go:707-717, :1372-1387).
   - The hold blocks reads only, so the PUBs and the PING already went out.
   - Fixed limits the 12 s does not reach: the conn deadline is the test bound (nats.go:1297-1314), and the client and server pings are 2 min apart [INFERENCE].
5. **Margin:** 12 s against 10 s is 2 s.

## 2. K26b (`kind-w6-k26b.patch`): sound, with one gap

1. **Applies and compiles.** The context (skip check, then `ctx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, roleKeepHandoverWindow)`) is at role_takeover.go:279-284. The map's ":278-280" is one line early. `fmt` and `time` are imported. The patch adds only the hold and its print.
2. **Keyed to row f.** `"hour-claimed-after"` appears only in row f (base :821, head :859). `-run …/^f_a_claim` runs only row f; the other "f" subtest at head :2245 is "f a kept…". There is no Once, so every `runTakenRoleDrain` for the role sleeps, and row f claims once. The callers (api.go, role_keep.go) are not in the files.
3. **Base fails at :829.**
   - `rig.waitDeadLetter(held)` (:829) calls `testwait.Eventually` (:437). Its end is "now.Add(time.Minute)" unless the deadline less 1 s comes sooner (testwait-base.go:34-40); with `-timeout 5m` it is 1 min.
   - Failure text: "testwait: …/f_a_claim_…: gave up waiting for the dead letter of event <id> after Eventually's one minute".
   - Row f runs no sweep, so only the claim's handover writes the dead letter.
   - Whether `shared.Fail` stops the subtest is not in the files; either way :829 fails first.
4. **Head passes.**
   - Head :470-478 is `testwait.Until`, which gives up at the binary deadline less 30 s (testwait-head.go:397, :403-408), about 4m30s after the binary starts.
   - `assertDeadLetterOf` checks only that the drop time falls between stored+1h and `rig.now()` (head :588-593), with no fixed tolerance.
   - The session clock is fake (`clocktest.New(time.Now())`, head :79), so the holder stays live.
   - **Gap:** the ctx that `startHandover` passes in is not in the files. If it carries a fixed deadline, the 62 s could pass it at the head.
5. **Margin:** 62 s against 60 s is 2 s, less the few ms between the goroutine's start and Eventually's start. The head's give-up (about 270 s) lies well past 62 s plus setup.

## 3. K17 (`kind-w8-k17.patch`): sound if two unread files allow it

1. **Applies and compiles.**
   - The F context is the same at F:582-587 and F@H:665-670.
   - The nats.go context is at base :1324-1327 and head :1342-1345.
   - `srv *Server` is at nats.go:150 at both. `FreezeReplies` (:431-434) calls `s.relay.freezeReplies()`.
   - `FreezeSharedReplies(t)` runs at once, so the freeze starts before `WriteJSON`, and `AfterFunc` thaws 7 s later.
2. **Keyed on the session name, but the freeze reaches every connection.** Only this test uses `ses_edge_reads_nothing` (T:737, T@H:762). Both rows reach the hold, one after the other. The freeze covers every connection of the shared server: `joinClient` calls `r.passReplies()` before `upstream.Read` and again before `client.Write`. Client-to-server bytes still flow, because `streamClient` checks only `gate`.
3. **Base fails at awaitSubscription, ended by the flush.**
   - The replica dials `bus.Connect([]string{url})` (F:160) with the URL from `testnats.URL`, which is the relay's address (nats.go:672-686). Its PONG is therefore frozen.
   - R:383 `conn.FlushTimeout(relaySocketFlushWait)` (5 s) times out → `socket.endNATS("flush a subscribe", err)` (R:385) → the log "listener: the relay socket could not reach NATS; it is closed" with `step` (R:624-625) → `end` sets `socket.subs = nil`.
   - No other wait ends the socket first:
     - The read deadline is `pongWait` = max(3×100 ms, 10 s), set from the sub frame's read (R:289-297).
     - The 100 ms watch asks the broker over HTTP.
     - `subscribed()` is true while there are no subs.
     - The small pings fit in socket buffers [INFERENCE].
   - The test then fails at F:529 `t.Fatalf("the socket of %s took no subscription", …)` after 1 min. Cleanup prints the replica's log (F:188-192). After the thaw nothing subscribes again, so the base cannot pass.
4. **Head passes on give-up waits, as far as the files show.**
   - The rig is built with `withFlushWait`, `withCheckEvery`, `withUpgradeWait` and `withWriteWait` all set to `PastTheRun`, plus `withSocketClock(fake)` (T@H:757-761).
   - `dialCounted` calls `dialSubscribed` (F@H:679), the flush is R@H:391 `FlushTimeout(socket.sockets.flushWait)`, and the waits are `testwait.Until` (F@H:590-611).
   - Within the 7 s: `pongWait` is very long, the fake clock sends no pings, and the server's 10 s write deadline is not reached [INFERENCE].
   - **Not settled by the files:**
     - `bus.Connect`'s client options. A short `PingInterval` could make nats.go call the connection stale at both arms.
     - `answeredRequests(t)` and the owner rig's NATS traffic during the process-wide freeze.
5. **Margin:** 7 s against 5 s is 2 s, less the sub frame's travel.

## 4. K22 (`kind-w7-k22.patch`): broken

1. **Applies and compiles.** The contexts at dpop.go:8-17 and :71-76 match. The patch adds `time`; `sync` is already imported. It adds only the hold and its print.
2. **Keyed correctly.** The first signed POST `/v1/interests/subscribe` in the test process is B15's register (L:437 → :348 → :328). Login (L:201), the trade (L:251) and the upgrade signing (L:369) use other paths.
3. **The base does not fail at L:330.**
   - The sleep sits after `d.base.RoundTrip(signed)` returned (dpop.go:70-74) and does not watch the request's context. Client.Timeout cancels only through that context, so `Do` returns the response with a nil error [INFERENCE: net/http, not in the files].
   - L:333 `answer, _ := io.ReadAll(response.Body)` drops any read error, and A's status is 200, so register passes.
   - Meanwhile `relayLiveTokenLife = 20 * time.Second` (L:48) feeds `WithAccessLifetime` (L:118). B took the socket's expiry from `LiveUntil` (R:158, :167) and closes 4401 at it (R:663-668, :720-721).
   - The order is trade (L:435), then open (:436), then the 32 s register, so the socket closes about 20 s after the trade, inside the hold.
   - The base then fails at L:440 `client.next(15 * time.Second)` → F:431 "the socket closed (%v) before a frame arrived".
4. **The head fails the same way.** The order is the same (L@H:492-497), and the signer has no Timeout (L@H:181-191), so register returns 200 after 32 s, on a socket that is already closed. It fails at F@H:517. L@H:670 shows that live sockets close `relaySocketCloseExpired` at the token's expiry.
5. **Margin is moot.** 32 s against 30 s is 2 s on paper, but any hold over 30 s at this site outlives the 20 s token.

## 5. p5200 (`kind-p5200.patch`): base result is a race

1. **Applies and compiles.** The contexts at session_relay_test.go:222-227 and :303-308 are the same in both copies. `fmt`, `strings` and `time` are imported (:8, :15, :19). The patch adds only the hold, its print and the channel.
2. **Keyed correctly.** It keys on the test name, the `ses_two_` prefix and a channel of capacity 1. s2's first frame is `held` (base :149-150).
3. **The base may fail elsewhere first.**
   - `standIn.frames <- frame` (:229) runs after the answer, so `two.receive` (:150) waits out the 5 s with no fixed bound.
   - On the product side, a frame with no receipt by its sent time + 3 s (:129, receipt deadline :2601-2615) makes `rememberProbe` return `relayPaused` (:2238-2240). The relay then pauses 2 s (:130).
   - The late `Received` triggers `rewind(relayRewindReply)` (:1392-1395, :2137-2140, :2172-2173), and the relay restarts.
   - The comment says "Every other restart keeps a consumer with nothing awaiting an ack" (:1432). s2's frame is still awaiting an ack, so the consumer is created again [INFERENCE: `RestartAtFloor` is in internal/bus, not given].
   - The named checks fail only if one of the base's two to four immediate `Info` reads lands inside that gap. Those reads and the restart both start a few ms after the late receipt, and nothing in the source orders them.
   - If no read lands in the gap, `again` (:207) is a stale resend. Its Done is dropped (`if !live { … return }`, :2790-2793), and `awaitAcked` (:210) gives up at about 4m30s. If the Done beats the epoch-2 restart, the base passes.
4. **Head passes.**
   - It tolerates a missing consumer (head :124-140); only an ack floor at or past `seq` fails it.
   - `requireStillPending` is an Until (:142).
   - `newest` drains the resends (:216, :252, :297), and the final Until answers Done to every frame.
   - Every test wait gives up only at the give-up, and the 60 s ack wait is not reached.
5. **Margin:** 5 s against 3 s is 2 s.

## Strongest risk across the five

**K22 cannot yield a pair.** The 32 s hold at B15's first register outlives the 20 s token (`relayLiveTokenLife = 20 * time.Second`, L:48 and L@H:50) of the socket opened just before it. So the head fails at F@H:517, "the socket closed … before a frame arrived". The base fails at the same step (F:431), not at L:330. A hold that sleeps does not turn the 30 s Client.Timeout into an error, and `call` drops the body-read error (`answer, _ := io.ReadAll(response.Body)`, L:333) [INFERENCE: net/http]. For the base to fail at L:330, the hold must return an error when the request's context ends. And no hold over 30 s placed after `rig.open` in a test with a 20 s token can let the head pass.
