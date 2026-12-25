# Fresh reader on forcing.patch (subagent Start126v2Reader, 2026-12-25; it read only excerpts and ran nothing)

**Verdict:** the patch is a sound forcing. It adds only the holds and their log lines. Each send the server reads parks on its own hold. Nothing waits on a hold, I found no deadlock, and the harness's cleanup fails nothing at either commit. Four points need care:

- **Failure line:** the base's failure will print at `:56`, not `:37`.
- **Same-connection resends:** a resend on a connection that is already parked gets no hold and no log line of its own.
- **Kind spelling:** the files do not show that the hook reports a client connection's kind as `"Client"`.
- **Head guard:** the files do not give the head's guard length.

## 1. Only holds and log lines; no call changed and no line moved
- The hunk is `@@ -51,12 +51,12 @@`, so it has 12 lines before and 12 after. Only lines 54 and 59 change, and each keeps its old text and gains one statement after a `;`:
  - `before := testnats.AwaitSettledStream(t, js, bus.Stream).Config; held := testnats.HoldStreamRequests(t, bus.Stream)`
  - `})); held("the start")`
- Both excerpts start at line 30. The 8th line is `t.Fatalf("start the listener's stream with %d replicas and byte limit %d: %v", ...)`, which is line 37 at both commits.
- Lines 49–62 are the same at both commits. The head differs only at line 35 (`append(listenerStreamOptions(cfg), startGuardAtGiveUp(t))...`), which is outside the hunk, so the hunk applies at the same place on both.
- The diff's `index dd244dcdd8..7a0601f8f3` names one starting file version. Since line 35 differs, it can match at most one commit. A plain `git apply` ignores this line; only a 3-way apply uses it.
- The new file has `//go:build odatrace`, two constants and one function. Through `Hook(t)` it also installs the process-wide hook (`natsserver.MeasureHook.Store(&hook)`). From then on, every instrumented point on every server records an event under the Hooks lock. That recording is passive; only the `ClientPublish` holds block anything.
- **Line in the log:** `startListenerStream` begins with `t.Helper()` (line 34). Go's `testing` package prints a helper's `t.Fatalf` at the caller's line, so the log will say `stream_replicas_test.go:56`, not `:37`. The arming `t.Logf` prints at `:54`, because `HoldStreamRequests` also calls `t.Helper()`. The returned closure is not marked as a helper, so `held("the start")` prints at `hooks_stream_requests.go:94`. [INFERENCE: 56 rather than 59 assumes Go reports a call spread over several lines at its opening parenthesis.]

## 2. Is each send held on its own hold?
**Where the hook sits.** `server-patch-client-publish.txt` puts the call after the gateway-reply block and before the subscription match:
```
 		return true, false
 	}
+	measurePublish(c, acc, "client.publish")
 	// Match the subscriptions. We will use our own L1 map if
```
In `processInboundClientMsg` this comes after `c.mu.Unlock()` and after `if isGWRouted { c.handleGWReplyMap(msg); return true, false }`, and before `r = acc.sl.Match(string(c.pa.subject))`. So the server parks the request before matching it to any subscription, and no client lock is held. The JetStream API never sees a held request.

**Which goroutine parks.** The callers file gives the chain `readLoop` → `c.parse(bufs[i])` → `processInboundMsg` → `c.processInboundClientMsg(msg)`. zz_measure.go says: "A hook that blocks holds the calling goroutine at that point". So the hold parks that connection's server read loop.

**`report`'s loop** (testnats-hooks.go):
```go
for _, hold := range h.holds {
    if hold.fired || !accepts(e, hold.point, hold.match) { continue }
    hold.fired, hold.event = true, e
    wasReleased := hold.Released()
    close(hold.reached)
    if f := hold.onReached.Load(); f != nil { (*f)() }
    if wasReleased { continue }
    parked = hold
    break
}
h.mu.Unlock() ... if parked != nil { <-parked.release }
```
Each hold fires once, and the first hold that is reached but not released ends the loop. So each send the server reads gets the next unused hold.

**First send:** held on hold 1.

**Resend on the same connection:** not on a hold of its own. The parked read loop reads nothing more, so the resend waits in the socket buffer behind the held send. It gets no hold and no "held send" line. It is still kept past the guard: the server cannot read it before the release or the cleanup, and it is lost if the client drops the connection. So "one hold per send" is exactly "one hold per connection". The bus's own "envoy nats stream request unanswered; sending it again" warnings, if the run prints them, are the only record of these resends.

**Resend on a new connection after a silent cut:** a new connection has its own server read loop. `continue` skips the holds already used, so the resend parks on the next hold and gets its own log line.

**Is 200 enough?** The parked read loop also never answers the client's PINGs. bus-connect-silent-cut.txt sets `silentCutPingInterval = time.Second` and `silentCutMaxPingsOut = 2`, and the first redial waits at most `promptRedialJitter = 50 * time.Millisecond`. [INFERENCE from nats.go, which is not in the files: the client drops the connection at the third ping tick with no PONG, 2–3 s after the park.]

The start keeps resending: `sentAgain` loops with no limit on sends. It starts at `firstReadLimit = 630 * time.Millisecond`, doubles with `r.limit = min(2*r.limit, RequestTimeout)`, and pauses 25 ms between sends.

That makes about one hold per 2–3 s: roughly 12–18 holds in 36 s at the base, and 15–23 in the head's 45 s. 200 is about ten times that. It would run short only if the start's call site passed a much shorter interval to `detectSilentCuts(interval)` (a full cycle under about 0.18 s). That call site is not in the files.

**After the release:** because of `if wasReleased { continue }`, the first matching event after the release uses up every remaining disarmed hold in one pass. This does no harm, and the `wentOn` flag logs it once.

**Kind spelling:** the match requires `e.Kind == "Client"`. zz_measure.go says "Kind its kind (CLIENT, JETSTREAM, SYSTEM, ACCOUNT)", and `kindString` is not in the files. [INFERENCE from nats-server source outside the brief: it returns `"Client"`.] If it returned `"CLIENT"`, the patch would hold nothing.

## 3. Can anything other than the start reach a hold?
- **Route connections:** a routed message goes to `processInboundMsg`, which calls `processInboundClientMsg` only at line 4566. [INFERENCE: that call is the `CLIENT` case; the switch body is not in the files.] A route would also report the kind "Router", which the match refuses.
- **System, internal JetStream and account clients:** zz_measure.go's comment shows these kinds do reach `client.publish`, so the callers file is not complete. `e.Kind == "Client"` refuses them. [INFERENCE: their subjects there are reply or internal subjects anyway.]
- **The test's own `js`:** it is a client connection, and the match has no client-name or server filter, so `js` could be held. But between line 54 and the start's return, the test sends nothing on `js`. Lines 56–59 only build settings (`listenerSettings` is `return config.Service{...}`, line 30) and call the start. The next use of `js` is line 61, after the start returns, and by then the release has happened at the head.
  - Only a `js` request already in flight when the holds arm could be caught; `AwaitSettledStream`'s code is not in the files.
  - At the base such a catch changes nothing, because the test does not use `js` before the start fails.
- **Short gap at arming:** the first loop arms the holds and the second loop sets their callbacks. A send in that gap would park with no log line and no timer. The start has not begun yet, so only a stray in-flight request could fall into it.
- **Other tests:** the hook is process-wide and the match is not limited to this cluster. The `-tests` filter should leave only this subtest, but the files do not show how `forced-order.sh` turns `-tests` into `-run`.

Nothing in the files lets any of these make the base fail for a reason other than the start's guard.

## 4. Waiting, release, cleanup and deadlock
- **Nothing waits on a hold.** The helper never calls `hold.Reached(t)` or `Await`, and the returned closure only logs.
- **The release has its own timer.** In the callback: `if !first.IsZero() { return }; first = time.Now(); release = time.AfterFunc(streamRequestHold, ...)`, with `streamRequestHold = 45 * time.Second`. That is 45 s from the first reach, on the timer's own goroutine.
- **Every hold ends released or disarmed.** `free` calls `Release` on reached holds and `Disarm` on the rest. `Disarm` is `hold.disarmed.Store(true); hold.Release()`.
  - The harness flags a hold only when `!hold.wasReached() && !hold.disarmed.Load()`. After `free`, no hold meets that test, including one reached after `free` ran.
  - Cleanups run last-in first-out. `Hook` registers its check first, then the 200 `Release` cleanups, then the helper's cleanup, and at the head `client.Close` last. So `free` runs before the check.
  - At the base, `release.Stop()` stops the timer before it fires, since 36 s is less than 45 s.
- **No deadlock.**
  - `report` holds `h.mu` and the callback then takes `mu`.
  - The timer takes `mu`, reads `held` and `first`, releases `mu`, and then calls `free()` with no lock held.
  - The cleanup holds `mu` only around `release.Stop()`, which does not wait for a running timer function.
  - `free` touches only channels, a `sync.Once` and an atomic.
  - No code takes `h.mu` while holding `mu`, so the two locks can never wait on each other.
  - A parked server goroutine holds no lock: `h.mu` is released before `<-parked.release`, and `c.mu` before `measurePublish`.
- **No data race found.** `hold.event` is written and read under `h.mu` in the same goroutine. [INFERENCE: each callback must capture its own `hold`, which needs Go 1.22 loop variables; go.mod is not in the files.]
- **Log-only side effect:** a send reached between the timer's read of `held` and `free()` prints "held send N+1" and is released at once. The "released the N held sends" line then leaves it out of the count.

## 5. What the log will show
**Base, in order:**
1. `126-start: the settle returned; armed 200 holds ...` at `:54`.
2. One `126-start: held send k, $JS.API.STREAM.INFO.<stream> from client "<name>" on <server>, <t> after the holds were armed` line per connection. These are plain `fmt.Printf` lines. The first request is `js.StreamInfo(Stream)` from `ensureStreamWithConfig`. [INFERENCE: this assumes `ConnectOwningStream` sends no other STREAM request first.]
3. The failure `start the listener's stream with ...` at `:56`, with an error ending "the start's hang guard passed after 36s: context deadline exceeded" (`hangGuard`'s cause, wrapped by `unansweredUntil`). The line itself carries no elapsed time; the 36 s shows in that error text and in the `--- FAIL (…s)` duration.
   - The guard starts at `ensureStreamWithConfig`'s entry (`hangGuard(ctx, startGuardOf(ctx))`, where `startHangGuard = 36 * time.Second`). The first reach comes just after, so the failure comes about 9 s before the release would.
4. No "released" line. However, one `126-start: after the release, ... went on unheld` line can follow the failure. The cleanup's `free()` lets a parked read loop go on, and a resend buffered behind it can reach `report` before `Hook`'s cleanup clears the hook. That line's wording says "after the release" although no timer release happened.
5. `held("the start")` does not print, because `t.Fatalf` ends the goroutine first.

**Head:**
1. The same arming line and held lines.
2. `released the N held sends 45s after the first was reached`.
3. `after the release, ... went on unheld`. The order of steps 2 and 3 is not fixed: the timer prints only after `free()`, and a read loop freed by `free()` can print its line first. That send may also be a stale resend from a dropped connection, not the send that answered the start.
4. `126-start: the start returned <≈45 s or more> after the holds were armed, with N sends held`, followed by line 61.

**Ways the head can pass without waiting out the hold:**
- **No send matches:** the `Kind` spelling, an API prefix, or the stream name is wrong. The log then has no "held send" lines and says "with 0 sends held", and the base passes too. Because `free` disarms every unreached hold, the harness's "armed and never reached" check never fires here.
- **All 200 holds are used before the release:** the 201st send passes with no log line, and the start returns before 45 s "with 200 sends held". This needs a cycle under about 0.23 s.
- **A server is stopping:** `if !h.stoppingLocked(e.Store)` skips holds on it. No server stops in this test.

**A way the head can fail instead:** its guard is `bus.WithStartHangGuard(untilGiveUp(t))`. If `testwait.GiveUpAt` falls less than about 45 s, plus the start's own time, after the start, the head fails at the start's line at the give-up. `GiveUpAt` is not in the files.

**Ways the base can fail at another line:**
- `Hook`'s `t.Fatal("another test's forced-order hook is installed...")`, printed at `:54`, if any other hook is installed.
- Lines 49–54, which run before the holds are armed and which the patch does not change.
- **Possible early failure:** if `unanswered()` does not count a dropped-connection error as unanswered, the start fails before 36 s. It still fails at the start's line, but with different error text. `unanswered()` and `Bounded` are not in the files.

The cleanup fails nothing (see 4), and I found no data race.

## Strongest risk
The run's log will place the base's start failure at `stream_replicas_test.go:56`, not `:37`, because `startListenerStream` calls `t.Helper()` on line 34. A check that looks for `:37` will call a correct base failure "a failure at another line". Judge the base by the `start the listener's stream with ...` text and the `hang guard passed after 36s` error instead.