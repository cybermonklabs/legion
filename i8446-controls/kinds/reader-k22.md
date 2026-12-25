# Fresh reader on K22's second kit (subagent K22v2Reader, 2026-12-25; it read only excerpts and ran nothing)

I ran nothing; everything below comes from reading the files. Short answer: the patch should fail the base at L:330 when the 30 s `Client.Timeout` ends the request context, and should let the head pass after a 31 s hold. Two things in that rest on code outside the files: how the test's socket client reads, and how the listener stores a register. Both are named below.

File names used: **P** = `kind-w7-k22v2.patch`, **D** = `dpop-base.go`, **LB**/**LH** = `L-base-3f670058.go`/`L-head-ce2be684.go`, **RB**/**RH** = `R-base.go`/`R-head.go`, **C** = `net-http-client.go`.

## 1. Does it apply and compile, and add only the hold?
**Yes.**
- **Hunk 1 (`@@ -8,10 +8,13 @@`)** matches D:8-17 (`"net/http"` … `base http.RoundTripper`). It adds `"time"` and `var forcedK22 sync.Once`. `sync` is already imported (D:10).
- **Hunk 2 (`@@ -71,6 +74,20 @@`)** matches D:71-76 (`if err != nil {` / `return nil, err` / `}` / `if next := resp.Header.Get("DPoP-Nonce")…` / `d.mu.Lock()` / `d.nonce = next`). That is 6 context lines plus 14 added lines, so 20, as the header says.
- **Both commits:** `dpop-same-at-head.txt` says "empty above means dpop.go is the same at both". The `index f217bbc2af` line is the same base blob v1 used.
- **Paths:** the patch's path is `packages/envoy/internal/cipherclient/dpop.go`, so it applies from the monorepo root.
- **Compile:** every name used is in scope: `resp` (D:70), `r`, `time.After`, `http.MethodPost`, and the builtin `println`. The return `nil, r.Context().Err()` matches `(*http.Response, error)`.
- **Only the hold:** it adds the gate `r.Method == http.MethodPost && r.URL.Path == "/v1/interests/subscribe"`, the once-per-process `forcedK22.Do`, two `println`s, and the `select` on `time.After(31 * time.Second)` or `r.Context().Done()`. The context-end branch does `_ = resp.Body.Close(); return nil, r.Context().Err()`. After 31 s the original code runs unchanged.

## 2. Is the first signed `POST /v1/interests/subscribe` the register of `held`?
**Yes, and no earlier request is held.**
- `newRelayLiveRig(t, relayLiveOptions{stub: true})` (LB:680, LH:735) takes the `if options.stub {` branch (LB:107-109, LH:110-112). That branch has no broker, no `login` and no trade.
- Before the register, the only signed requests are the two upgrade signings in `rig.open` (LB:685, LH:740). Each signs `http.NewRequest(http.MethodGet, "http://"+origin+relaySocketPath(s.id), nil)` (LB:364, LH:404). That is a GET on a different path, so the gate skips it.
- The next request is `rig.register(t, held, heldToken, "epoch-1")`:
  - base: LB:686 → LB:348 → `s.signer.Do` at LB:328
  - head: LH:741 → LH:388 → LH:339 → LH:362
- Its URL is `"http://127.0.0.1:"+port+path` (LB:320), so `URL.Path` is `/v1/interests/subscribe`.
- `forcedK22` is one variable shared by every `dpopTransport` in the test binary, so this register is the one held.
- What I could not check: helpers outside the files (`waitHealthy`, `startEdgeLiveHub`, any `TestMain`). Nothing shows them sending a signed POST to that path.

## 3. Base: does the 30 s Timeout end the hold with an error at L:329-330?
**Yes.**
- The signer has `Timeout: 30 * time.Second` (LB:178). Its request has a background context (`http.NewRequest`, LB:320).
- `Client.do` sets `deadline = c.deadline()` (C:623), which is `time.Now().Add(c.Timeout)` (C:199-201). `send` forks the request (C:261-263) and calls `setRequestCancel` (C:264).
- `*dpopTransport` is not a known transport: `knownRoundTripperImpl` reaches `return false` (C:346). So C:365 is skipped and C:379-380 runs: `req.ctx, cancelCtx = context.WithDeadline(oldCtx, deadline)`.
- That request is the `r` that the hold watches. `r.Context().Done()` closes at the deadline with `context deadline exceeded`. Nothing cancels it sooner: `stopTimer` runs only after `RoundTrip` returns (C:266-268).
- The timer goroutine sets `timedOut.Store(true)` at the same deadline (C:413-414). `Client.do` then wraps the error: `err = &timeoutError{err.Error() + " (Client.Timeout exceeded while awaiting headers)"}` (C:748-749). `uerr` wraps that again in `url.Error{Op: urlErrorOp(...), URL: urlStr, Err: err}` (C:645-648).
- The register's answer is not retried: `RoundTrip` returns on `err != nil` (D:28-31).
- Expected output:
  - stderr: `FORCED K22: the register's request context ended inside the hold: context deadline exceeded`
  - then the `t.Fatalf` at LB:330: `POST /v1/interests/subscribe: Post "http://127.0.0.1:<A port>/v1/interests/subscribe": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`. The `%s %q: %s` layout comes from `net/url`, which is not in the files [INFERENCE].
- **Caveats:**
  - Because `call` (LB:319) and `register` (LB:338) both call `t.Helper()`, the failure is printed at **LB:686**, not LB:330.
  - The suffix depends on a race. If the context's own timer ends the hold and `didTimeout()` runs before C:414 sets the flag, the text is just `…: context deadline exceeded`. The test still fails at L:330.
- **Can anything fail first?** No:
  - The test goroutine is blocked in `Do` for the whole 30 s.
  - The sockets are opened before the hold, and their checks do not reach the test goroutine: `watch` checks every 1 s and pings (RB:656-681, :691). A socket that closed would only be seen after `call` returns.
  - The register's answer from A already arrived before the hold started.
  - The stub's answers have `ExpiresAt` an hour ahead and `ValidFor` 8 s (LB:189).
  - v1's 20 s broker token does not apply here: `relayLiveTokenLife` is used only at LB:118 and LB:227, both off the stub path.

## 4. Head: does the hold end after 31 s and the test pass?
**Yes, as far as the files show.**
- The signer has no Timeout: `signer: &http.Client{ Transport: cipherclient.NewDPoPTransport(key, transport), }` (LH:189-191). So `c.deadline()` is zero and `setRequestCancel` returns `nop, alwaysFalse` (C:359-361).
- The request context is `ctx := testwait.Context(t)` (LH:348-350). The hold therefore ends at `time.After(31 * time.Second)` and returns the answer.
- `callInWait` returns an error only if `testwait.PastGiveUp(ctx)` (LH:364, :371). Even a failed body read returns the status with a nil error, so a 200 passes LH:388.
- `testwait` itself is not in the files. That the context ends only at the give-up rests on its name, not on its code.

Fixed limits at the head during the 31 s:
| Limit | Value / code | Effect |
|---|---|---|
| Token expiry | `expires` from `LiveUntil` at upgrade (RH:166, :175), timer at RH:669; stub `ExpiresAt: time.Now().Add(time.Hour)` (LH:203) | none |
| `relayLiveCheck` | 1 s via `-X main.relaySocketCheckBuild` (LH:51, :82; RH:75, :115) | each tick asks the stub, which answers active, not held, same caller, so `verdict` returns `0, ""` (RH:726-736) |
| `ValidFor` 8 s | only how long answers are cached | the existing test already keeps `kept` open past that, through `stillOpen(relayLiveCloseBound)` (LH:751) [INFERENCE] |
| `pongWait` | `max(3*1s, relaySocketPongFloor=10s)` = 10 s (RH:47, :297-298) | renewed by each pong (RH:304-307); B pings every tick (RH:692, :705) |
| Check context | `relaySocketCheckWait` 10 s (RH:45, :766) | the stub answers locally |
| Listener `WriteTimeout` | not in the files | A wrote the register's answer before the hold; the sockets are hijacked WebSockets [INFERENCE] |

- After the hold, `publish`, `heldClient.next(testwait.UntilGiveUp(t))`, `requireClosed`, `stillOpen`, the dial (401) and `requireNoViolation` (LH:742-755) all run unchanged. None measures time since the register.
- Not in the files: whether A's registration still delivers 31 s after A answered it, for example if the interest has a lifetime.

## 5. Margin: 31 s against 30 s
**At least 1 s plus the round trip.**
- The deadline is fixed at the start of `Do` (C:623). The 31 s timer starts only after `d.base.RoundTrip(signed)` returns (D:70). So the context ends about 1 s + RTT before `time.After` fires.
- At the head the margin does not matter, because there is no 30 s bound.
- **What could eat it:** only a stall of the test process longer than about 1 s right at the 30 s mark. The context is cancelled by an `AfterFunc` goroutine, while `time.After`'s channel is filled directly. After such a stall both cases could be ready, and `select` might pick `time.After`. Then the base's register returns 200: LB:333 ignores the body-read error, and the base would pass. This is unlikely on an unloaded run alone.
- An RTT of 30 s or more would fail before the hold starts, with no FORCED print.

## Strongest risk
The head's pass depends on code that is not in the files. B closes a socket after 10 s without a pong (RH:297-298, :304-307), and the hold lasts 31 s. So the test's `relaySocketClient` (`startRelaySocketClient`, not given) must keep reading in the background and answering B's 1 s pings while the test goroutine is blocked in the register. If it does not, both sockets close during the hold and the head fails at LH:743.

Two things suggest it is safe:
- A successful `sub` writes nothing back (RH:357-402), so no data frame waits for the test before the publish.
- The client is driven through channels (`client.pongs`, `client.closed`, `client.giveUp`, LH:440-451), which points to a background reader.

Neither is proof.
