# Ping584v3Reader (fresh-reader subagent, 2026-12-25; it read only excerpts and ran nothing)

**Verdict:** the patch applies and compiles at both commits. It fixes the order and fails the base at `:766` in every base run, with one exception: a data write that is already running at the moment `:744` shuts the gate. The files I was given cannot rule that case out. The head passes; its only extra cost is 20 s spent in `:770`'s give-up wait. I ran nothing; these answers come from reading the files.

## 1. Same bytes, compiles at both: yes

**It applies.** Each hunk's context lines are the same at both commits, tab for tab:
- **Imports hunk:** the lines `"encoding/base64"`, `"encoding/json"`, `"errors"` / `"net"`, `"net/http"`, `"net/http/httptest"` are lines 6–11 in both `F-imports-*` files.
- **Listener hunk:** both `F-rig-revoke-*` files contain `if config.held != nil {` / `server.Listener = config.held.listen(server.Listener)` / `}` / `server.Start()` / `t.Cleanup(server.Close)`.
- **New-types hunk:** both contain `rig.clock.advance(oauthwire.MaxValidFor + time.Second)` / `}` / blank / `func describeUpgrade(response *http.Response) string {`.
- **The patch is well-formed.** The third hunk adds 36 lines, which matches `-293,6 +294,42`. Its blank context line is a single space.

**Line offsets.** The excerpts carry no line numbers. The head file adds the `flushWait`, `socketClock`, `controlWrites`, `checkContext` and `upgradeWait` blocks before the install line, so at least one commit takes the hunks at an offset. `git apply` accepts an offset when every context line matches. [INFERENCE: tool behaviour]

**It compiles:**
- **`fmt`:** neither import list has `"fmt"`, so there is no duplicate import. The patch uses `fmt` once.
- **The type assertion and the embedded `Conn`:** both commits have `type heldConn struct { net.Conn; held *heldWrites; …}` (`F-held-base.txt`, `TR-head.go`), so `c.Conn.(*heldConn).Conn.Write(p)` resolves. Both `heldListener.Accept` versions return `&heldConn{Conn: conn, held: l.held}` on success, so the assertion cannot panic.
- **Helpers:** `current()` and `time` exist at both commits.
- **Do not stack it with F-584:** that patch also adds `"fmt"` at the same point.

## 2. Is the order fixed? Yes, except for one narrow window

**Every ping skips the gate until the data write comes.**
- A server ping is 2 bytes: gorilla builds it as `buf = append(buf, b0, b1)` plus `data...`, and the base passes `nil` data.
- The patch checks `if !c.data && len(p) <= 2` before it reads the gate. So every ping before the flag goes to the inner conn: before `:744`, during it and after it.
- Such a ping holds `c.mu` only for a 2-byte TCP write, and never waits at the gate.

**The first gated data write takes the lock first.**
- The first write longer than 2 bytes made while `current() != nil` sets `c.data = true` and sleeps inside gorilla's `write`, after `<-c.mu`.
- From then on, each ping waits at `case <-c.mu:` against `case <-timer.C: return errWriteTimeout`.

**Data writes before the gate shuts do not set the flag:** the test `c.held.current() != nil` is false for them.

**The window: a data write that is running when the gate shuts.** If a data write reads `current()` as nil in the wrapper, and `:744` runs before `heldConn.Write` reads `if gate := c.held.current(); gate != nil`, that write waits at the gate holding `c.mu` without setting the flag. The frame's write then queues behind it on `c.mu` with no timer. This needs a server data write in flight at `:744`. `dialStalled` is not in the files, so I cannot rule it out.

That the frame's first `Write` is longer than 2 bytes rests on gorilla's frame builder, which is outside the excerpt. [INFERENCE]

## 3. Is `:766` the first check to fail at the base? Yes, in the normal timeline

Take t0 as the moment the frame's write starts its 20 s sleep while holding `c.mu`.

- **The ping ends the socket at about t0 + 10.1 s.**
  - The next tick (about 100 ms; `:718` uses `2*relaySocketTestCheck`) calls `WriteControl(websocket.PingMessage, nil, time.Now().Add(socket.sockets.writeWait))`.
  - It times out after 10 s. Then `err != nil && !socket.ended.Load()` runs `socket.end(0, "")`, which does `ended.Store(true)`, `drop()`, `close(socket.done)` and `socket.conn.Close()`.
  - Later ticks get nothing from the `pinging.CompareAndSwap` while that ping waits.
- **`:746` passes, even after the end.**
  - `held()` returns `socket.heldMsgs`, and `enqueue` raises it with `heldMsgs++`.
  - The pump runs `settle(1, next.bytes)` only after `socket.write` returns.
  - `drop()` settles only `len(socket.queue)`, and the frame being written is already out of the queue. So the count stays at least 1 until the gate is released.
- **`:750` passes at about t0 + 20 s.** `heldConn.Write` runs `waiting.Add(1)` only after the sleep. It checks the gate before it writes, so the closed conn does not stop it from waiting there.
- **`:751` passes:** `if socket.ended.Load() { return false, true }`.
- **`:761` passes:** `pinging || socket.ended.Load()`.
- **`:765`–`:766` fails.** The margin is about 9.9 s: a 20 s sleep against a ping timeout of at most about 10.1 s.

Both rows build their own `held := &heldWrites{}` and rig, so each row fails at `:766`. The guard line therefore prints twice per run, once per row.

Orderings that pass, or fail at another line:
- **The `:744` window from answer 2 can pass.** `:750` would see the earlier write at once, `:751`'s `TryLock` would fail, and `:761` would see `pinging` within about 100 ms. `:765` would then read `ended` as false, so `:766` passes.
- **A late ping can pass.** If the watch loop starts the ping about 9.9 s or more after t0 (a verdict's broker call near its 10 s bound, or a 10 s stall), `ended` can still be false at `:765`. If the verdict times out instead, it calls `end(code, reason)`, which still fails at `:766`.
- **`:750` fails if `testwait.Until` gives up less than about 20 s after `:745`.** `testwait.go` is not in the files.
- **`:746` fails if the socket ends before the frame is queued** (`enqueue`: `if socket.ended.Load() { … return }`). That needs load, and the unpatched test has the same exposure.

## 4. Is the plain `bool` safe under `-race`? Yes

- Every write after the hijack runs under gorilla's channel lock: both `write` and `WriteControl` do `<-c.mu` … `defer func() { c.mu <- struct{}{} }()`. The send that releases the lock happens before the next receive that takes it.
- A ping whose timer fires returns before it calls `Write`.
- The writes before the hijack (the 101 response) happen in the server's goroutine before the socket goroutines start.
- `c.Conn` and `c.held` are set once, when the conn is built. The gate read goes through `held.mu`.
- Control writes at the head go through `writeControl`, whose source is not in the files. The unpatched head checks `waiting != 1` at `:814` while a ping is in flight, so the ping cannot reach `heldConn.Write`; it must wait on gorilla's lock. [INFERENCE]

## 5. Head: passes through give-up waits; the bypass never runs; counts unchanged

**The bypass never runs.** Checks fire only when the fake clock advances (`withSocketClock(fake)`, `withCheckEvery(testwait.PastTheRun)`), and the first `fake.Advance` is in `row.start` (`:729`), after `:770`. So no write of 2 bytes or less happens before the flag. [INFERENCE: the client sends no pings] Even before the gate shuts, the bypass would match `heldConn.Write`'s nil-gate path, `return c.Conn.Write(p)`, which changes `waiting` only when a gate is shut.

**The 20 s goes to `:770`.**
- The flood frame's write sets the flag, sleeps 20 s under `c.mu`, and then waits at the gate with `waiting` = 1.
- `:770` is `held.waitHeld` → `testwait.Until`, so it waits through the 20 s.
- Nothing else wants `c.mu` during that time: there is no tick and no close.

**After `:770`, the state is the unpatched head's.**
- The data write waits at the gate holding the lock, and the bypass is off.
- The revoke row's ping and both rows' close writes wait in `WriteControl`, not at the gate.
- `:814` (`held.waiting.Load()`) reads 1, and `:811` (`counted.read.Load() - subscribed`) reads 0.
- `:790` compares the close deadline with `before` and `closing.origin`. Both are taken after the sleep, so the 20 s does not reach that check.

**Cost and side effect:**
- Each row takes about 20 s longer.
- Every rig built with `withHeldWrites` gets the hold, for example `TestARelaySocketWhoseWriteFailsIsDroppedAtOnce`, whose comment requires it to "drop within 12 s". That matters only if the forced run runs more than this test.

## Strongest risk

**The `:744` window.** The patch decides "gate shut" twice: once in the wrapper's `current()` and again in `heldConn.Write`. A server data write that runs between those two reads waits at the gate without setting the flag, and the base then passes `:766`. Whether any data write can be running at `:744` depends on `dialStalled`, which is not in the files.

There are two ways to close it:
- **Read `dialStalled`** and confirm that the server writes nothing after it returns.
- **Read the gate once in the wrapper:** when `current()` is nil and the flag is unset, write straight to the inner conn. At the head this changes nothing, because it matches `heldConn.Write`'s nil-gate path.