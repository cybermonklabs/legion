# Ping584v4Reader (fresh-reader subagent, 2026-12-25; it read only excerpts and ran nothing)

I read every file in the directory, including `row584-parts.md`, `Q-*.go`, `R-stop-*` and the older patches. I ran, applied and built nothing, so each apply or compile claim below comes from reading the source. Line numbers for T, the test file, are counted from each excerpt's stated first line. In short: v4 applies at both commits, closes v3's window, forces `:766` at the base with about 9.9 s to spare, and leaves the head passing.

## 1. Same bytes at both commits, and compiles at both: yes [INFERENCE: not applied or built]

**Every context line exists at both commits:**
- Hunk 1 is the import block. Lines 6–11 are the same in `F-imports-base-00940de7.txt` and `F-imports-head-e812cf13.txt`: `"encoding/base64"` … `"errors"`, `"net"`, `"net/http"`, `"net/http/httptest"`. Neither file already imports `"fmt"`.
- Hunk 2 is the gate's install. `F-rig-revoke-base.txt` and `F-rig-revoke-head.txt` both hold `registerV1Routes(...)`, `server := httptest.NewUnstartedServer(...)`, `if config.held != nil {`, `server.Listener = config.held.listen(server.Listener)`, `}`, `server.Start()` and `t.Cleanup(server.Close)`.
- Hunk 3 is the end of `revoke`. Both files hold `rig.clock.advance(oauthwire.MaxValidFor + time.Second)`, `}`, a blank line, then `func describeUpgrade(response *http.Response) string {`, `if response == nil {` and `return "no response"`.

**Hunk headers:** they carry the base's line numbers (`@@ -219,7 +220,7 @@`, `@@ -293,6 +294,42 @@`). At the head the same lines sit 45 lines lower: `row584-parts.md` gives "`F:219-225` = `F@H:264-270`" and "`F:292-297` = `F@H:337-342`". So hunks 2 and 3 apply at an offset of 45 there, and hunk 1 applies at the same line. The line `index acf266dbb7..567d4dc623` names the base's blob, the same one as in `f584-broker.patch` (`acf266dbb73`). `git apply` uses that line only when it falls back to a 3-way merge. The counts are right: hunk 3 adds 36 lines (6 → 42). Since patch-id leaves out line numbers and index lines, both arms should get the same patch-id [INFERENCE].

**Compile:**
- The patch uses `heldWrites`, `current()` and `heldConn` with its embedded field `Conn`. At the base they are in F (`F-held-base.txt`: `type heldConn struct { net.Conn; held *heldWrites; mu sync.Mutex; deadline time.Time }`). At the head they are in `TR-head.go`, in the same `package main`, with the same struct.
- `net` and `time` are already imported at both commits. `fmt` is added and used.
- `config.held` is a pointer at both commits (`config.held != nil`, `config.held.listen(...)`), the same expression v3 used.
- `c.Conn.(*heldConn)` is a valid assertion, because `*heldConn` implements `net.Conn`.
- Not checked: any Bazel nogo lint rules. `f584-broker.patch` used `fmt.Println` in the same file and was run.

## 2. Does v4 close v3's window? Yes

**The code:**
```go
if !c.data {
    if len(p) <= 2 || c.held.current() == nil {
        return c.Conn.(*heldConn).Conn.Write(p)
    }
    c.data = true
    …
}
return c.Conn.Write(p)
```
- The only wait at the gate is in `heldConn.Write` (`<-gate`, or `writeByDeadline` called from it).
- The wrapper calls `heldConn.Write` only through the final `return c.Conn.Write(p)`. That line runs only when `c.data` was already true or was just set.
- So until the flag is set, no write, ping or data, reaches the gate, and no write can hold gorilla's lock there.

**The moment `:744` (`held.hold(t)`) shuts the gate:**
- `hold` sets `held.gate` under `held.mu`, and `current()` takes the same lock. A write already inside the wrapper has read the gate either before or after that.
- **It read "open":** it goes to the inner conn and never calls `heldConn.Write`. v3's second read of the gate no longer happens.
- **It read "shut":** a ping (≤ 2 bytes) is bypassed on its length. A data write sets the flag and sleeps. If an earlier data write takes the flag this way, the data still goes first: the frame published at `:745` then waits behind it, and the outcome is the same.
- The frame published at `:745` always reads "shut", because it is published after `hold` returns.

**Why the length test holds:**
- A server ping with nil data is exactly 2 bytes (`gorilla-conn-370-480.txt`, G:427–437: `buf = append(buf, b0, b1)`, then `if c.isServer { buf = append(buf, data...) }`).
- The first write of a data frame is a JSON `relayMsgFrame{Op: "msg", …}` (`Q-base`), far longer than 2 bytes. When gorilla uses `writeBufs`, `net.Buffers.WriteTo` writes the header first, which is at least 4 bytes for a payload over 125 bytes [INFERENCE: stdlib behaviour, not in the files].

**`c.data` has no race:** after the hijack, every write runs under gorilla's `c.mu` (G:386 `<-c.mu`, G:455 `case <-c.mu:`). Before the gate shuts, the wrapper only reads the flag.

**What remains:** a ping can still take gorilla's lock before the data write. It writes its 2 bytes to the inner conn and releases the lock, and it never holds it at the gate.

## 3. Does sending open-gate writes to the inner conn change anything else? No check sees a change, except the intended one at `:750`

**Write deadline:**
- gorilla calls `c.conn.SetWriteDeadline(deadline)` right before each write (G:396, G:469). `forced584Conn` has no such method, so `heldConn`'s runs: `c.setWriteDeadline(at); return c.Conn.SetWriteDeadline(at)`. It records the value and also sets it on the inner conn, so a write sent to the inner conn carries its correct TCP deadline.
- Only the gated path reads the recorded value. During the 20 s sleep nothing overwrites it: gorilla sets it only under `c.mu`, which the sleeping write holds. `socket.write`'s `socket.conn.SetWriteDeadline` sets only gorilla's own field.
- One small difference: `reached := time.Now()` is taken after the sleep, so the deadline that `heldConn` extends on release leaves out those 20 s. At both commits the release comes after the conn is closed, so the write fails either way. The head's `:822` needs only that it fails.

**`heldConn.Write`'s open-gate path:** it is the same code at both commits (`F-held-base.txt` and `TR-head.go`). With the gate nil it is just `return c.Conn.Write(p)`, so sending the write to the inner conn has the same effect.

**Sending ≤ 2-byte writes past a shut gate before the flag:** this changes only the base's pings after `:744`. At the head no ping happens before `:729`: the check runs on the fake clock (`withSocketClock(fake)`, `withCheckEvery(testwait.PastTheRun)`), and by `:729` the flag is set.

**Counts:**
- **Base `:750` (`waiting > 0`):** `waiting` now rises only when the flagged write leaves its 20 s sleep, and no ping can raise it. This is how the forcing works. Without this delay, `:751` (writeMu locked) and `:761` (`pinging`) would pass at once and `:765` would read `ended == false`.
- **Head `:811` (`read != 0`):** after `:767` no byte reaches the client. The frame's write is in its sleep and then at the gate, and the ping and the close both wait on `c.mu`. This is unchanged.
- **Head `:814` (`waiting != 1`):** the flagged frame write is the only write at the gate. The second frame waits on `writeMu`, and the ping and the close wait on `c.mu`. This is unchanged.

## 4. Base: `:766` is still the first check to fail, with about 9.9 s of margin

**Timeline (T0 = when the frame's write takes `c.mu` and starts its sleep):**
1. `:746` (`frames > 0`) passes within milliseconds. The frame stays counted while its write is in flight, because `settle` runs only after the write returns (`Q-base`).
2. The next 100 ms tick's ping waits in `WriteControl` with a 10 s timer. The base rig sets no `writeWait`: `F-rig-revoke-base` has `if config.writeWait > 0`, `T-base:736` passes no `withWriteWait`, and `row584-parts.md` gives the default as `R:42` = 10 s.
3. At T0 + 10.1 s or earlier, `return errWriteTimeout` (G:458) leads to `socket.end(0, "")`, so `ended` is true.
4. At T0 + 20 s the write enters `heldConn.Write` and `waiting` becomes 1, so `:750` passes.
5. `:751` and `:761` return on `socket.ended.Load()`.
6. `:765` reads `ended`, and `:766` fails with `t.Fatal("the socket ended before the close was requested")`.

The margin is 20 s − 10 s − at most 0.1 s for the tick, so at least 9.9 s. Both subtests run the same setup, so both fail at `:766`.

**Orderings:**
- A ping in flight at `:744`, or any ping before the data write: it goes to the inner conn, and the outcome is the same.
- An earlier data write in flight at `:744`: if it read "open" it goes to the inner conn; if it read "shut" it takes the flag. The outcome is the same either way.
- **A pass is possible only if no ping starts until about T0 + 10 s,** with the watch loop stuck in a verdict for close to 10 s. A verdict that times out ends the socket itself (`row584-parts.md`: "An answer slower than 10 s ends the socket as `broker_unavailable`"), which again fails at `:766`. With the local stub broker this is not plausible.
- **A failure at another line:** `:750` gives up if the give-up is less than about 20 s away. The same would happen if a ping sent to the inner conn blocked on a full TCP send buffer: its write error sets `writeErr`, and the data write then returns before it reaches the gate. That needs far more data than the 2-byte pings send [INFERENCE].

## 5. Head: yes, it passes through give-up waits alone [INFERENCE: not run]

1. `:769`'s frame takes the flag and sleeps 20 s, then waits at the gate, so `:770` passes after about 20 s.
2. `:771` and `:772` (`frames > 1`) pass.
3. **Revoke row:** after the advance, the ping is recorded and its `WriteControl` waits on `c.mu` with a 24 h deadline (`withWriteWait(PastTheRun)`), so `:730` passes. Then comes the revoke. The close is recorded with a 200 ms deadline and times out on `c.mu` (G:457–458, a net error whose `Timeout()` is true), which satisfies `:786`–`:796`. Then the conn closes.
4. `:810`, `:811` and `:814` hold as described in answer 3. In the stop row, `:818` holds.
5. On release, the write fails on the closed conn, so `:822` passes.

Every product timeout on this path is 24 h or the give-up. The 8 s cached broker answer only makes the verifier ask the stub again, and the stub answers "live" until the revoke. I inferred that `rec.write` calls gorilla's `WriteControl` from `:793`'s "the close write behind the held writer returned %v, want the timeout of its deadline"; the controlWrites test file (`relay_socket_control_writes_test.go`) is not among the files.

## Strongest risk

The forcing reaches beyond this test.
- The wrapper is installed in `newRelaySocketReplica` for every rig with `config.held != nil`. So any other test in the same binary that uses `withHeldWrites` also gets the 20 s sleep before its first gated data write. `T-head:833-835` shows `TestARelaySocketWhoseWriteFailsIsDroppedAtOnce` doing so, with `heldWrites{deadlines: true}` and a comment saying it "requires the socket to drop within 12 s".
- In this test, each subtest prints `FORCED 584-ping` once, so a run prints it twice. The earlier F-584 runs printed "FORCED 584" once, and `row584-parts.md` says forced-run.sh reports "FORCED 584 once". If that script expects exactly one print, or if the arm runs without `-run` limited to this test, a run can be miscounted or fail elsewhere.
- Both arms also now spend about 20 s per subtest inside give-up waits (`:750` at the base, `:770` at the head), so a run needs well over 40 s of give-up left.

Within this test itself I found no ordering that passes at the base.