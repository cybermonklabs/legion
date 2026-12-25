# Kit584Reader (fresh-reader subagent, 2026-12-25; it read only excerpts and ran nothing)

I found no defect that would stop any patch from applying or compiling, or that would turn a head pass into a fail. The broker, stop and pump patches make the base fail at their target lines in every ordering short of a 7.8–10 s stall of a goroutine. The ping patch does not fix the order in every run. In the rare runs it misses, the base passes instead of failing at `:766`. I ran nothing.

Some files this depends on were not given to me. These are `brokertokentest.go` (for `Answers`), the control-write recorder file CW (for `origin`), `testwait.go` (for what `Holds` means) and the line numbers of `relay_socket.go` (R). Where a claim rests on them, I name the source as `row584-parts.md` (the map), not a file I read.

**1. `f584-broker.patch`**

1. **Applies, same bytes: yes.**
   - **Imports:** the hunk's context is `"encoding/base64"` … `"net/http/httptest"`. Both import excerpts have those lines at 6–11, and neither has `"fmt"`.
   - **`revoke`:** the context is a blank line, `func (rig *relaySocketRig) revoke(token string) {`, `rig.broker.Says(…)`, `rig.clock.advance(oauthwire.MaxValidFor + time.Second)`, `}` and a blank line. `F-rig-revoke-base.txt` and `-head.txt` both have these lines. At the head the hunk lands at an offset, which `git apply` accepts.
   - **What it adds:** the hold and its print, and also a new handler. `rig.broker.Answers(token, …)` writes `Content-Type: application/json` and the JSON of `ciphertoken.Introspection{}`.
   - **Not checked:** that this answer is the same as the one `Says(token, ciphertoken.Introspection{})` gives, and that `Answers` exists with this signature. `brokertokentest.go` is not in the folder. The map says the recorded runs printed "FORCED 584" once each, but those runs were at 33193a61 and b54a87af, not at these two commits.
2. **Base fails at `:791`:** "the connection was still open %s after %s, want it dropped within %s".
   - **The bound:** `within: 2*relaySocketTestCheck + relaySocketCloseGrace + time.Second`. That is 2.2 s: `relaySocketTestCheck = 100 * time.Millisecond` (`F-imports-base`), and a 1 s grace (from the map, which says `R:46`).
   - **Why it fails:** the drop comes at least 1.5 s (the sleep) + 1 s after `started`. `end` calls `WriteControl(…, deadline)` with `deadline := time.Now().Add(socket.sockets.closeGrace)` (R-base). gorilla waits `select { case <-c.mu: … case <-timer.C: return errWriteTimeout }`, and `c.mu` is held by the write at the gate. 2.5 s is more than 2.2 s in both lock orders, so this is no race.
   - **Ways the base can pass:**
     - (a) In the data-first order, the ping's 10 s timer calls `socket.end(0, "")` inside the 2.2 s window. That needs the ping to have started 7.8–10 s before `:769`, which means the test goroutine stalled that long. A stall over 10 s fails `:766` instead, and that was there before the patch.
     - (b) The cache is already stale (setup took over 8 s) and a tick asks the broker between `Says` and `Answers`. That run shows no "FORCED 584" line.
   - **Other lines:** the patch cannot fail any earlier line. `revoke` is called only from `:773`.
3. **Head passes only through give-up waits.** `T@H:733` (`rig.revoke`) runs after the first check's ping at `:730`, so the late answer is the verdict at `:736`.
   - `:790` holds. `deadline` is taken after the verdict returns, so it is at least `before`+1.5 s+200 ms. That is not `Before(before.Add(closeGrace))`, and it is no later than `origin`+grace, if CW sets `origin` at the call. CW is not in the folder.
   - `:786`, `:793`, `:810` and `:822` are `testwait.Receive`/`Until` waits.
   - The broker client has no `Timeout`, and the check context is `context.WithCancel(giveUp)` (`T@H:755-759`).

**2. `f584-stop.patch`**

1. **Applies: yes.**
   - **Context:** `_ = socket.conn.Close()` / `return` / `}` / `socket.sockets.logger.Info("listener: relay socket closed",` / `slog.String(…)` / `deadline := time.Now().Add(socket.sockets.closeGrace)`. Both R excerpts have it.
   - **The line that differs** between base and head is outside the hunk. It is `socket.conn.WriteControl(` at the base and `socket.sockets.writeControl(socket.conn,` at the head.
   - **The `-642` header** cannot be checked, because the R excerpts have no line numbers. The map puts the head 8 lines later, which `git apply` accepts as an offset.
   - **What it adds:** only the hold and its print.
   - **Scope:** the hold applies to every `end(websocket.CloseServiceRestart, …)`. In the excerpts that is only `stop()` (`ends.Go(func() { socket.end(websocket.CloseServiceRestart, relaySocketReasonStopping) })`). It also touches any other test that stops sockets, unless the run filters with `-run`.
2. **Base fails at `:791`**, "…want it dropped within 2s", with `within: relaySocketCloseGrace + time.Second`.
   - **Why:** the drop comes at least 1.5 s + 1 s after `started`. `:791`'s timer starts at `started` (`:786`). `:730`'s `time.After` starts later, inside the `row.close` goroutine, so `:791` normally reports first.
   - **`:730` may report as well** ("the listener's stop did not return…"). After `:791`, the cleanup `held.release(); <-closed` races `stop()`'s return against `:730`'s timer.
   - **Passing** needs the ping's timeout to call `end(0, "")` before `end` stores `ended`. That takes a stall of about 10 s at `:765`.
   - **Revoke row:** it ends with 4403. `endOnce` makes the cleanup's later `stop` do nothing, so the hold never runs there.
3. **Head passes through give-up waits** at `:786`, `:793`, `:810` and `:818`.
   - **`:790` holds.** `before` is taken before `go stop()`, and `deadline` is taken after the sleep. The upper bound depends on CW's `origin`, as in the broker block.

**3. `f584-pump.patch`**

1. **Applies at both.** `Q-base` and `Q-head` read the same.
   - The import context (`"errors"`, `"log/slog"`, `"sync/atomic"`, blank line, nats line, `)`) is lines 5–10.
   - The second hunk's context is lines 96–101: `slog.String(… err.Error()))`, `socket.end(0, "")`, `}`, `return`, `}`, `}`.
   - **What it adds:** only the hold, its print and `"time"`.
   - **Scope:** the sleep sits after the `if !errors.Is(err, errRelaySocketEnded)` block, so it runs on both kinds of error. It touches every failed pump write in the package.
2. **Base fails at `:796`**, "the socket was still held after the close and the gate's release". It fails first in "a revoke", the first row.
   - **Why the write fails:** `:793` (`held.release()`) lets the held write through onto a conn that is already closed. Either `SetWriteDeadline` or `Write` fails (`F-held-base` `heldConn.Write`). `socket.write` then returns `errRelaySocketEnded` because `ended` is set, and the pump sleeps 3 s before `defer close(socket.pumped)`.
   - **Why `:795` gives up:** `testwait.Holds(2*time.Second, …)` stops at 2 s. The release path through `pumped` is the map's reading (`R:309`, `R:180`); those lines are not in my files.
   - **In the ping-first order** the data write gets `c.writeErr` and takes the same path.
   - **Passing** would need `<-closed` (`:794`) to take more than 1 s, which would need a slow `stop()` in the stop row.
   - **Other lines:** no earlier line can fail, because nothing fails a write before `:793`.
3. **Head passes:** `T@H:821`'s release comes last, and `:822` is a `testwait.Until`. No timed check follows it.

**4. `f584-ping.patch`**

1. **Applies at both.**
   - The import hunk is the same as the broker patch's.
   - The listener hunk's context is `registerV1Routes…` / `server := httptest.NewUnstartedServer(…)` / `if config.held != nil {` / `}` / `server.Start()` / `t.Cleanup(server.Close)`.
   - The type hunk's context is `rig.clock.advance…` / `}` / blank line / `func describeUpgrade…` / `if response == nil {` / `return "no response"`.
   - Both `F-rig-revoke` files have all of this, and the line counts in the headers add up (+38).
   - **What it adds:** more than a hold. It also has a bypass: `return c.Conn.(*heldConn).Conn.Write(p)`.
   - **The bypass never runs at the head.** No ping is sent before `:729`, which is after the data write. So `T@H:811`'s byte count is unchanged.
   - **Scope:** the wrapper also wraps `TestARelaySocketWhoseWriteFailsIsDroppedAtOnce`'s rig. That test uses `held := &heldWrites{deadlines: true}` and `withHeldWrites(held)` (`T-head`, tail), so it would break unless the run filters with `-run`.
2. **Base fails at `:766`**, "the socket ended before the close was requested". The usual path:
   - The data write sets `c.data = true` and sleeps 12 s while it holds `c.mu`.
   - The next tick's ping waits in `WriteControl` on a 10 s timer. `writeWait` is 10 s; the head comment says "a write whose own deadline is 10 s", and the map says `R:42` at the base. At about t0+10.1 s the ping calls `socket.end(0, "")`, which sets `ended` first.
   - At t0+12 s the data write enters `heldConn.Write` with the gate still shut, so `waiting` becomes 1 and `:750` passes.
   - `:751` (`if socket.ended.Load() { return false, true }`) and `:761` (`pinging || socket.ended.Load()`) pass.
   - `:765` reads `ended`.
   - **Other lines:** no line before `:766` can fail. The wrapper acts only after `:744`, and `:746`–`:761` are waits bounded only by the give-up.
3. **Head passes:** the 12 s is spent inside `:770`'s `waitHeld`, a give-up wait.
   - `before` comes later, so `:790` is unaffected.
   - `:811` and `:814` (`waiting != 1`) still hold.
   - The first check at `:729` now asks the broker, because the 8 s cache is stale. It gets the live answer from `Says`.
4. **Order: not fixed in every run.** These are the ways a run misses:
   - **(a) A race when the gate shuts.** A ping's `forced584Conn.Write` reads `c.held.current()` as `nil`. Then `:744` shuts the gate. Then `heldConn.Write` reads `if gate := c.held.current(); gate != nil` and waits at `<-gate` while it holds `c.mu`. That gives the ping-first order. The data write then waits at gorilla's `write` (`<-c.mu`, with no timer), and the base passes with no "data write waits 12 s" print. The window is nanoseconds wide.
   - **(b) A 2 s margin.** If the first ping after the data write starts more than about 2 s later (12 s − 10 s), `ended` is still false at `:765`. The base then runs on: the close's 1 s `WriteControl` timeout, a drop well inside 2.2 s, and a pass.
   - **Neither the 12 s hold nor the ping's deadline makes `:750`, `:751` or `:761` wait until the give-up.**
     - `:750`: the data write reaches the gate after 12 s whatever has happened to the socket.
     - `:751`: it is satisfied either by `ended` or by the pump holding `writeMu`.
     - `:761`: it is satisfied either by `ended` or by the waiting ping.
   - **Every way the socket can end sets `ended`.** The ping's TCP deadline is set only once the ping holds `c.mu` (`c.conn.SetWriteDeadline(deadline)`), and a ping that skips the gate is written at once.
   - **A ping is 2 bytes:** `buf = append(buf, b0, b1)` with `data == nil`. A close frame has a code as its payload, so it is longer than 2 bytes.
5. **Compiles at both.**
   - `fmt` is missing from both import lists and is added. `net` and `time` are already there.
   - `heldConn` has an embedded `net.Conn` at both: `type heldConn struct { net.Conn; held *heldWrites; …}` in `F-held-base.txt` and in `TR-head.go`. `current()` exists at both, and `Accept` returns `&heldConn{Conn: conn, …}`, so the type assertion holds.
   - The declared type of `config.held` is not in the files. That it is `*heldWrites` is implied by `config.held.listen(...)`.
   - **The plain `bool` is safe under `-race`.** `c.data` is touched only when `current() != nil`. Every such `Write` runs inside gorilla's `write` (`<-c.mu` … `defer func() { c.mu <- struct{}{} }()`, which includes `writeBufs`) or inside `WriteControl` (`case <-c.mu:`). The channel's send→receive orders each `Write` after the one before it. The upgrade handshake's write runs with the gate open, so it never touches the field.

**Strongest risk across all four:** `f584-ping.patch` (4b). Whether the base fails at `:766` rests on a 2 s timing margin, and the race in 4a does too. When either misses, the run is a base pass that looks like a real result, not a run with no result. To make each base run usable, require the line "FORCED 584-ping: the data write waits 12 s" and the `:766` text in its log.

Two changes would remove the risk. Neither is tested:
- Raise the 12 s hold to about 20 s. At the head that time only moves into `:770`'s give-up wait.
- Send writes of at most 2 bytes straight to the inner conn whenever `!c.data`, without the gate check. Then no ping can reach `heldConn`'s gate before the data write.